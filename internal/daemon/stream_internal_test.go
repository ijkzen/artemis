package daemon

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// An idle stream must not look dead. The SDK fails a stream that stays silent
// for a few keep-alive intervals, so a stream that stopped sending them would
// stall every idle client and make every watch resync forever. The silent
// control shows the watchdog really is what keeps the others open.
func TestIdleStreamsStayReadable(t *testing.T) {
	const (
		// Generous heartbeat budget relative to the 5ms test keep-alive so a
		// loaded -race CI runner (especially Windows process scheduling) does
		// not starve keep-alives past the client watchdog.
		heartbeat = time.Second
		idle      = 4 * time.Second
	)
	streams := []struct {
		name string
		path func(session protocol.ID) string
	}{
		{"global feed", func(protocol.ID) string { return "/api/v1/events" }},
		{"session log", func(session protocol.ID) string {
			return "/api/v1/sessions/" + string(session) + "/log?follow=true"
		}},
	}
	modes := []struct {
		name      string
		keepAlive time.Duration
		silent    bool
	}{
		{"kept alive", 5 * time.Millisecond, false},
		{"silent", time.Hour, true},
	}

	for _, stream := range streams {
		for _, mode := range modes {
			t.Run(stream.name+" "+mode.name, func(t *testing.T) {
				t.Parallel()

				ts, _, session := streamServer(t, mode.keepAlive)
				req, err := http.NewRequest(http.MethodGet, ts.URL+stream.path(session), nil)
				if err != nil {
					t.Fatalf("build request: %v", err)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				live, err := clientkit.OpenEventStream(ctx, ts.Client(), req, heartbeat)
				if err != nil {
					t.Fatalf("open stream: %v", err)
				}
				defer func() { _ = live.Close() }()

				ended := make(chan error, 1)
				go func() {
					for {
						if _, err := live.Next(); err != nil {
							ended <- err
							return
						}
					}
				}()
				select {
				case err := <-ended:
					if !mode.silent {
						t.Fatalf("idle stream ended with %v, want it kept open", err)
					}
					if !errors.Is(err, clientkit.ErrStalled) {
						t.Fatalf("silent stream ended with %v, want ErrStalled", err)
					}
				case <-time.After(idle):
					if mode.silent {
						t.Fatal("a silent stream was not stalled within the heartbeat timeout")
					}
				}
			})
		}
	}
}

// streamServer serves the API without auth, sending a keep-alive comment
// every keepAlive, and returns it with its store and a session to follow.
func streamServer(t *testing.T, keepAlive time.Duration) (*httptest.Server, *state.Store, protocol.ID) {
	t.Helper()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	h := NewHandler(store, protocol.Meta{}, nil, agent.New(store, agent.Options{}), nil, false)
	h.keepAlive = keepAlive
	srv, err := protocol.NewServer(h)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts, store, protocol.ID(session.ID)
}

// The protocol promises SSE clients that reconnect on their own a retry
// advisory of three seconds. It rides on the first event of every stream,
// once, and on no later one.
func TestStreamsAdviseTheReconnectDelayOnce(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	ts, store, session := streamServer(t, time.Hour)

	// The feed opens before the event it is waiting for: an event on another
	// session is what wakes it up. The log stream replays one event and ends
	// with log.synced.
	feed := openRaw(t, ctx, ts, "/api/v1/events")
	log := openRaw(t, ctx, ts, "/api/v1/sessions/"+string(session)+"/log?after=0&follow=false")
	if _, err := store.CreateSession(ctx, sessionWorkspace(t, store, session), ""); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if first := firstFrame(t, "global feed", feed); !strings.Contains(first, "retry: 3000") {
		t.Errorf("the feed's first frame has no reconnect advisory:\n%s", first)
	}
	if first := firstFrame(t, "session log", log); !strings.Contains(first, "retry: 3000") {
		t.Errorf("the log's first frame has no reconnect advisory:\n%s", first)
	}
	if second := firstFrame(t, "session log", log); strings.Contains(second, "retry:") {
		t.Errorf("the log's second frame repeats the advisory:\n%s", second)
	}
}

func sessionWorkspace(t *testing.T, store *state.Store, session protocol.ID) string {
	t.Helper()
	got, err := store.GetSession(context.Background(), string(session))
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	return got.WorkspaceID
}

// openRaw issues GET and returns the response body as a line reader, failing
// on a non-200. The body is closed when the test ends.
func openRaw(t *testing.T, ctx context.Context, ts *httptest.Server, path string) *bufio.Reader {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+path, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		t.Fatalf("GET %s = %d, want 200", path, resp.StatusCode)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return bufio.NewReader(resp.Body)
}

// firstFrame reads one Server-Sent Events frame, up to and including the
// blank line that ends it. The reader belongs to its stream: a frame read
// may buffer the one after it.
func firstFrame(t *testing.T, name string, lines *bufio.Reader) string {
	t.Helper()
	var frame []string
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			t.Fatalf("%s: read a frame after %q: %v", name, strings.Join(frame, " / "), err)
		}
		if line = strings.TrimSuffix(line, "\n"); line == "" {
			return strings.Join(frame, "\n")
		}
		frame = append(frame, line)
	}
}

// A process that reconciled work left open by its predecessor announces
// server.restarted on the next global feed. The feed has no replay, so the
// notice is the only way a reconnecting client learns to resync.
func TestGlobalFeedAnnouncesAReconciledRestart(t *testing.T) {
	t.Parallel()

	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	h := NewHandler(store, protocol.Meta{}, nil, agent.New(store, agent.Options{}), nil, true)
	h.keepAlive = time.Hour
	srv, err := protocol.NewServer(h)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	req, err := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/events", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := clientkit.OpenEventStream(ctx, ts.Client(), req, 5*time.Second)
	if err != nil {
		t.Fatalf("open feed: %v", err)
	}
	defer func() { _ = stream.Close() }()

	envelope, err := stream.Next()
	if err != nil {
		t.Fatalf("first feed event: %v", err)
	}
	if envelope.Type != protocol.EventServerRestarted {
		t.Errorf("first feed event = %s, want %s", envelope.Type, protocol.EventServerRestarted)
	}
	if envelope.SessionID.IsSet() || envelope.Durable.IsSet() {
		t.Errorf("server.restarted = %+v, want a global transient event", envelope)
	}
}
