package clientkit_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// TestConnectionStragglerSyncReachesLiveAndAllowsFocusSwitch protects the
// rule that one focused session stuck in retryable sync failures must not hold
// the whole connection in syncing or block a later focus switch to a healthy
// session: the attempt bounds its initial wait and goes live, and switching
// focus attaches the healthy session while the straggler is dropped.
func TestConnectionStragglerSyncReachesLiveAndAllowsFocusSwitch(t *testing.T) {
	t.Parallel()

	const slowID = protocol.ID("ses_01stragglerslow0000000001")
	const fastID = protocol.ID("ses_01stragglerfast0000000001")
	fake := newFakeConnServer()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if strings.HasSuffix(path, "/sync") {
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/sessions/"), "/sync")
			if id == string(slowID) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"type":"api","code":"internal","message":"boom","status":500}}`))
				return
			}
			// Mirror the real server's SessionSync envelope for the healthy
			// session id in the request path (fakeConnServer hardcodes one id).
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session": map[string]any{
					"id": id, "workspaceID": watchWorkspace, "directory": "/repo",
					"title": "healthy", "status": "idle", "created": 1, "updated": 1,
				},
				"watermark": 0, "messages": []any{}, "inbox": []any{},
				"questions": []any{}, "todos": []any{},
			})
			return
		}
		fake.ServeHTTP(w, r)
	})

	hooks := newConnHooks()
	conn, err := clientkit.NewConnection(clientkit.ConnectionConfig{
		Endpoint:                  "http://artemis.invalid",
		Pin:                       connPin,
		Tokens:                    clientkit.StaticToken("test-token"),
		Transport:                 clientkit.NewHandlerTransport(handler),
		BackoffBase:               20 * time.Millisecond,
		BackoffMax:                80 * time.Millisecond,
		InitialSessionSyncTimeout: 60 * time.Millisecond,
		Hooks:                     hooks.hookSet(),
	})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	conn.SetFocus([]protocol.ID{slowID})
	start := time.Now()
	_ = conn.Connect()
	awaitState(t, &hooks.states, clientkit.StateLive)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("reached live after %v with a straggler sync, want bounded by the initial sync timeout", elapsed)
	}
	if state := conn.State(); state != clientkit.StateLive {
		t.Fatalf("state after straggler timeout = %s, want live", state)
	}

	// Switch focus to the healthy session while the straggler is still retrying.
	conn.SetFocus([]protocol.ID{fastID})
	deadline := time.Now().Add(testWaitTimeout)
	for {
		hooks.mu.Lock()
		got := false
		for _, sync := range hooks.syncs {
			if sync.Session.ID == fastID {
				got = true
			}
		}
		hooks.mu.Unlock()
		if got {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the healthy session never synced after switching focus away from the straggler")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestConnectionCleanSessionWatchEndAllowsRefocus protects the cleanup of a
// session watch that ends cleanly on session.deleted: the finished watcher is
// removed from the connection's watch set and never marked stale, so focusing
// the id again starts a fresh watch instead of believing the dead one is live.
func TestConnectionCleanSessionWatchEndAllowsRefocus(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	conn, hooks, _ := newConn(t, fake, nil)
	mustConnect(t, conn, hooks, watchSession)

	deleted := durable(1, 1)
	deleted.Type = protocol.EventSessionDeleted
	fake.publishLog(deleted)

	// Wait for the deleted envelope to be delivered on the session stream.
	deadline := time.Now().Add(testWaitTimeout)
	for {
		hooks.mu.Lock()
		seen := false
		for _, envelope := range hooks.session[protocol.ID(watchSession)] {
			if envelope.Type == protocol.EventSessionDeleted {
				seen = true
			}
		}
		hooks.mu.Unlock()
		if seen {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("session.deleted was not delivered on the focused ledger")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Give sessionEnded a moment to run, then re-assert focus on the same id.
	conn.SetFocus([]protocol.ID{watchSession})
	for {
		hooks.mu.Lock()
		syncs := len(hooks.syncs)
		_, stale := hooks.stale[protocol.ID(watchSession)]
		hooks.mu.Unlock()
		if stale {
			t.Fatal("a clean session.deleted end marked the session stale")
		}
		if syncs >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("refocusing after a clean watch end did not spawn a new watch (syncs = %d, want 2)", syncs)
		}
		conn.SetFocus([]protocol.ID{watchSession})
		time.Sleep(10 * time.Millisecond)
	}
}
