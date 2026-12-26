package clientkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/protocol"
)

const (
	refreshTestSession   = "ses_0192f3a0-7b1c-7d2e-8f3a-123456789ab0"
	refreshTestWorkspace = "ws_0192f3a0-7b1c-7d2e-8f3a-123456789ab0"
)

// refreshListServer scripts list pages and holds one fetch open on a gate,
// while serving a live global SSE stream.
type refreshListServer struct {
	mu sync.Mutex

	mode bool // false: baseline handshake lists; true: paged refresh lists

	sessionsStarted chan struct{}
	releaseSessions chan struct{}
	failSessions    bool
	feeds           map[chan string]struct{}
	listCalls       int
}

func newRefreshListServer() *refreshListServer {
	return &refreshListServer{
		sessionsStarted: make(chan struct{}, 4),
		releaseSessions: make(chan struct{}),
		feeds:           map[chan string]struct{}{},
	}
}

func refreshTestWrite(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *refreshListServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/meta":
		refreshTestWrite(w, http.StatusOK, map[string]any{
			"protocolVersion": protocol.ProtocolVersion, "minClientVersion": "0.1.0",
			"eventSchemaVersion": 1, "serverVersion": "test", "fingerprint": "", "capabilities": []string{},
		})
		return
	case "/api/v1/events":
		ch := make(chan string, 16)
		s.mu.Lock()
		s.feeds[ch] = struct{}{}
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			delete(s.feeds, ch)
			s.mu.Unlock()
		}()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		for {
			select {
			case frame := <-ch:
				_, _ = io.WriteString(w, frame)
				w.(http.Flusher).Flush()
			case <-r.Context().Done():
				return
			}
		}
	}

	s.mu.Lock()
	mode := s.mode
	fail := s.failSessions
	release := s.releaseSessions
	s.listCalls++
	s.mu.Unlock()

	switch r.URL.Path {
	case "/api/v1/workspaces":
		if !mode {
			refreshTestWrite(w, http.StatusOK, map[string]any{"items": []any{map[string]any{
				"id": refreshTestWorkspace, "root": "/repo", "name": "initial", "revision": 1, "created": 1,
			}}})
			return
		}
		if r.URL.Query().Get("cursor") == "ws-2" {
			refreshTestWrite(w, http.StatusOK, map[string]any{"items": []any{map[string]any{
				"id": "ws_0192f3a0-7b1c-7d2e-8f3a-123456789ab2", "root": "/two", "name": "two", "revision": 1, "created": 1,
			}}})
			return
		}
		refreshTestWrite(w, http.StatusOK, map[string]any{
			"items": []any{map[string]any{
				"id": refreshTestWorkspace, "root": "/one", "name": "one", "revision": 2, "created": 1,
			}},
			"nextCursor": "ws-2",
		})
	case "/api/v1/sessions":
		if !mode {
			refreshTestWrite(w, http.StatusOK, map[string]any{"items": []any{}})
			return
		}
		s.sessionsStarted <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		if fail {
			refreshTestWrite(w, http.StatusServiceUnavailable, map[string]any{
				"code": "unavailable", "message": "list read failed",
			})
			return
		}
		if r.URL.Query().Get("cursor") == "ses-2" {
			refreshTestWrite(w, http.StatusOK, map[string]any{"items": []any{map[string]any{
				"id": "ses_0192f3a0-7b1c-7d2e-8f3a-123456789ab2", "workspaceID": refreshTestWorkspace,
				"directory": "/repo", "title": "page-two", "status": "idle", "created": 1, "updated": 2,
			}}})
			return
		}
		refreshTestWrite(w, http.StatusOK, map[string]any{
			"items": []any{map[string]any{
				"id": refreshTestSession, "workspaceID": refreshTestWorkspace,
				"directory": "/repo", "title": "page-one", "status": "idle", "created": 1, "updated": 2,
			}},
			"nextCursor": "ses-2",
		})
	default:
		http.NotFound(w, r)
	}
}

func (s *refreshListServer) publishEvent(t *testing.T, id string) {
	t.Helper()
	env := protocol.EventEnvelope{
		ID: protocol.ID(id), Created: 1, Type: protocol.EventSessionRenamed,
		Data:      jx.Raw(`{"title":"from-feed"}`),
		SessionID: protocol.NewOptID(protocol.ID(refreshTestSession)),
	}
	enc := new(jx.Encoder)
	env.Encode(enc)
	frame := "data: " + string(enc.Bytes()) + "\n\n"

	s.mu.Lock()
	feeds := make([]chan string, 0, len(s.feeds))
	for ch := range s.feeds {
		feeds = append(feeds, ch)
	}
	s.mu.Unlock()
	if len(feeds) == 0 {
		t.Fatal("no attached global feed to publish into")
	}
	for _, ch := range feeds {
		select {
		case ch <- frame:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out pushing into the global feed")
		}
	}
}

type refreshRecorder struct {
	mu          sync.Mutex
	trace       []string
	workspaces  []*protocol.WorkspaceList
	summaries   []*protocol.SessionList
	events      chan struct{}
	stateLiveCh chan struct{}
}

func (r *refreshRecorder) hooks() SyncHooks {
	return SyncHooks{
		OnState: func(from, to State, err error) {
			if to == StateLive {
				select {
				case r.stateLiveCh <- struct{}{}:
				default:
				}
			}
		},
		OnWorkspaces: func(_ context.Context, list *protocol.WorkspaceList) {
			r.mu.Lock()
			r.trace = append(r.trace, "workspaces")
			r.workspaces = append(r.workspaces, list)
			r.mu.Unlock()
		},
		OnSummaries: func(_ context.Context, list *protocol.SessionList) {
			r.mu.Lock()
			r.trace = append(r.trace, "summaries")
			r.summaries = append(r.summaries, list)
			r.mu.Unlock()
		},
		OnEvent: func(_ context.Context, envelope protocol.EventEnvelope) {
			r.mu.Lock()
			r.trace = append(r.trace, "event")
			r.mu.Unlock()
			select {
			case r.events <- struct{}{}:
			default:
			}
		},
	}
}

func (r *refreshRecorder) resetTrace() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trace = nil
}

func (r *refreshRecorder) snapshot() (trace []string, wsCount int, summaries []*protocol.SessionList) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.trace...), len(r.workspaces), append([]*protocol.SessionList(nil), r.summaries...)
}

func startRefreshTestConn(t *testing.T, srv *refreshListServer) (*Connection, *refreshRecorder) {
	t.Helper()
	rec := &refreshRecorder{events: make(chan struct{}, 16), stateLiveCh: make(chan struct{}, 8)}
	conn, err := NewConnection(ConnectionConfig{
		Endpoint:      "http://artemis.invalid",
		Tokens:        StaticToken("test-token"),
		Transport:     NewHandlerTransport(srv),
		ClientVersion: "0.1.0",
		BackoffBase:   20 * time.Millisecond,
		BackoffMax:    100 * time.Millisecond,
		Hooks:         rec.hooks(),
	})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	select {
	case <-rec.stateLiveCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("connection never became live: state %s err %v", conn.State(), conn.Err())
	}
	return conn, rec
}

// Refreshing a live connection pages both lists completely and replays events
// that arrived mid-fetch before the snapshot hooks, then resumes live delivery.
func TestConnectionRefreshListsPagesAndDeliversBufferedEventsBeforeSnapshots(t *testing.T) {
	t.Parallel()
	srv := newRefreshListServer()
	conn, rec := startRefreshTestConn(t, srv)

	srv.mu.Lock()
	srv.mode = true
	srv.mu.Unlock()
	rec.resetTrace()

	// Events published while the session pages are still loading must be
	// buffered, not delivered live behind the partial snapshot.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- conn.RefreshLists(ctx) }()

	select {
	case <-srv.sessionsStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("session refresh fetch never started")
	}
	srv.publishEvent(t, "evt_0192f3a0-7b1c-7d2e-8f3a-123456789bb1")

	// Prove the frame reached the feed buffer before letting the read finish.
	deadline := time.Now().Add(2 * time.Second)
	for {
		conn.mu.Lock()
		buffered := conn.feedBuffering && conn.feedBuf != nil && conn.feedBuf.Len() == 1
		conn.mu.Unlock()
		if buffered {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("live feed event was not buffered during RefreshLists")
		}
		time.Sleep(1 * time.Millisecond)
	}
	if trace, _, _ := rec.snapshot(); len(trace) != 0 {
		t.Fatalf("hook deliveries happened before the fetch completed: %v", trace)
	}
	close(srv.releaseSessions)

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("RefreshLists: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RefreshLists never finished")
	}

	trace, wsCount, summaries := rec.snapshot()
	wantOrder := []string{"event", "workspaces", "summaries"}
	if fmt.Sprint(trace) != fmt.Sprint(wantOrder) {
		t.Fatalf("hook order = %v, want %v", trace, wantOrder)
	}
	if wsCount != 2 {
		t.Fatalf("workspaces deliveries = %d, want 2 (handshake + refresh)", wsCount)
	}
	if len(summaries) != 2 || len(summaries[1].Items) != 2 ||
		summaries[1].Items[0].Title != "page-one" || summaries[1].Items[1].Title != "page-two" {
		t.Fatalf("summaries did not concatenate both pages: %d deliveries, last=%+v", len(summaries), summaries)
	}

	conn.mu.Lock()
	buffering := conn.feedBuffering
	conn.mu.Unlock()
	if buffering {
		t.Fatal("feed stayed in buffering mode after RefreshLists")
	}

	// A subsequent live event flows straight through without another refresh.
	srv.publishEvent(t, "evt_0192f3a0-7b1c-7d2e-8f3a-123456789bb2")
	select {
	case <-rec.events:
	case <-time.After(2 * time.Second):
		t.Fatal("live feed event never arrived after RefreshLists")
	}
}

// A failed list read never delivers partial snapshots and never strands the
// live global feed in its temporary buffer.
func TestConnectionRefreshListsFailureReleasesFeedBufferAndSkipsSnapshots(t *testing.T) {
	t.Parallel()
	srv := newRefreshListServer()
	conn, rec := startRefreshTestConn(t, srv)

	srv.mu.Lock()
	srv.mode = true
	srv.failSessions = true
	srv.mu.Unlock()
	_, wsBefore, sumBeforeLists := rec.snapshot()
	sumBefore := len(sumBeforeLists)
	close(srv.releaseSessions) // fail immediately, no gate needed

	err := conn.RefreshLists(context.Background())
	if err == nil {
		t.Fatal("RefreshLists succeeded against a 503 session read")
	}
	_, wsAfter, sumAfterLists := rec.snapshot()
	sumAfter := len(sumAfterLists)
	if wsAfter != wsBefore || sumAfter != sumBefore {
		t.Fatalf("failed refresh delivered partial lists: workspaces %d->%d summaries %d->%d", wsBefore, wsAfter, sumBefore, sumAfter)
	}
	conn.mu.Lock()
	buffering := conn.feedBuffering
	conn.mu.Unlock()
	if buffering {
		t.Fatal("failed RefreshLists left the feed buffering events")
	}

	srv.publishEvent(t, "evt_0192f3a0-7b1c-7d2e-8f3a-123456789bb3")
	select {
	case <-rec.events:
	case <-time.After(2 * time.Second):
		t.Fatal("feed event did not flow after failed RefreshLists")
	}
}

// A connection that is not live refuses manual refreshes without hitting HTTP.
func TestConnectionRefreshListsRefusesWhenNotLive(t *testing.T) {
	t.Parallel()
	srv := newRefreshListServer()
	conn, err := NewConnection(ConnectionConfig{
		Endpoint: "http://artemis.invalid", Tokens: StaticToken("t"), Transport: NewHandlerTransport(srv),
	})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	if err := conn.RefreshLists(context.Background()); !errors.Is(err, ErrNotLive) {
		t.Fatalf("RefreshLists on a disconnected connection = %v, want ErrNotLive", err)
	}
	srv.mu.Lock()
	calls := srv.listCalls
	srv.mu.Unlock()
	if calls != 0 {
		t.Fatalf("not-live RefreshLists made %d list calls", calls)
	}
}
