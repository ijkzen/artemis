package clientkit_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/tlsutil"
	"github.com/ijkzen/artemis/protocol"
)

// connPin is the pin every connection test pairs with.
var connPin = [32]byte{0x01}

// stateChange is one OnState report.
type stateChange struct {
	from, to clientkit.State
	err      error
}

// stateRecorder collects OnState reports.
type stateRecorder struct {
	mu      sync.Mutex
	changes []stateChange
}

func (r *stateRecorder) record(from, to clientkit.State, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.changes = append(r.changes, stateChange{from, to, err})
}

func (r *stateRecorder) states() []clientkit.State {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]clientkit.State, 0, len(r.changes))
	for _, change := range r.changes {
		out = append(out, change.to)
	}
	return out
}

func (r *stateRecorder) recorded() []stateChange {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]stateChange(nil), r.changes...)
}

// testWaitTimeout bounds a poll for something the connection loop should do.
// The shared helpers used 10s while inline polls used 5s; under a full-suite
// -race run every package competes for CPU, and 5s was not enough, so a
// correct implementation failed its deadline. One budget for all polls.
const testWaitTimeout = 30 * time.Second

// awaitState fails the test unless the machine reported want within a moment.
// Transient states count: the poll may miss them as the last one.
func awaitState(t *testing.T, r *stateRecorder, want clientkit.State) stateChange {
	t.Helper()
	return awaitOccurrence(t, r, want, 1)
}

// awaitOccurrence fails the test unless the machine reported want at least n
// times within a moment. It tells a second live from the first.
func awaitOccurrence(t *testing.T, r *stateRecorder, want clientkit.State, n int) stateChange {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var last stateChange
		seen := 0
		for _, change := range r.recorded() {
			if change.to == want {
				seen++
				last = change
			}
		}
		if seen >= n {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("state machine never reached %s %d times; states so far: %v", want, n, r.states())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// connHooks collects what one connection delivers.
type connHooks struct {
	mu         sync.Mutex
	states     stateRecorder
	workspaces []*protocol.WorkspaceList
	summaries  []*protocol.SessionList
	syncs      []*protocol.SessionSync
	events     []protocol.EventEnvelope
	session    map[protocol.ID][]protocol.EventEnvelope
	stale      map[protocol.ID]error
}

func newConnHooks() *connHooks {
	return &connHooks{
		session: map[protocol.ID][]protocol.EventEnvelope{},
		stale:   map[protocol.ID]error{},
	}
}

// hookSet builds the SyncHooks that record into h.
func (h *connHooks) hookSet() clientkit.SyncHooks {
	return clientkit.SyncHooks{
		OnState:      h.states.record,
		OnWorkspaces: func(_ context.Context, list *protocol.WorkspaceList) { h.addWorkspaces(list) },
		OnSummaries:  func(_ context.Context, list *protocol.SessionList) { h.addSummaries(list) },
		OnSync:       func(_ context.Context, sync *protocol.SessionSync) { h.addSync(sync) },
		OnEvent:      func(_ context.Context, envelope protocol.EventEnvelope) { h.addEvent(envelope) },
		OnSessionEvent: func(_ context.Context, id protocol.ID, envelope protocol.EventEnvelope) {
			h.addSessionEvent(id, envelope)
		},
		OnStale: func(_ context.Context, id protocol.ID, reason error) { h.markStale(id, reason) },
	}
}

func (h *connHooks) addWorkspaces(list *protocol.WorkspaceList) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.workspaces = append(h.workspaces, list)
}

func (h *connHooks) addSummaries(list *protocol.SessionList) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.summaries = append(h.summaries, list)
}

func (h *connHooks) addSync(sync *protocol.SessionSync) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.syncs = append(h.syncs, sync)
}

func (h *connHooks) addEvent(envelope protocol.EventEnvelope) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, envelope)
}

func (h *connHooks) addSessionEvent(id protocol.ID, envelope protocol.EventEnvelope) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.session[id] = append(h.session[id], envelope)
}

func (h *connHooks) markStale(id protocol.ID, reason error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stale[id] = reason
}

func (h *connHooks) snapshot() (workspaces int, summaries int, syncs int, events int, sessionEvents int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, list := range h.workspaces {
		workspaces += len(list.Items)
	}
	for _, list := range h.summaries {
		summaries += len(list.Items)
	}
	syncs = len(h.syncs)
	events = len(h.events)
	for _, envelopes := range h.session {
		sessionEvents += len(envelopes)
	}
	return
}

// fakeConnServer scripts every endpoint a connection touches. Request counts
// and timestamps let tests prove that a terminal failure never retried, that
// retries honor the schedule, and that a gated capability was never called.
type fakeConnServer struct {
	mu           sync.Mutex
	protocol     string
	fingerprint  string
	capabilities []string
	minClient    string
	// metaStatus, when non-zero, is the status every /meta answers with.
	metaStatus int
	// apiStatus, when non-zero, is the status authenticated endpoints answer
	// with while failNextAuth lasts.
	apiStatus int
	// failNextAuth is how many more authenticated responses fail. The rest
	// succeed. failPath, when non-empty, restricts the failures to paths with
	// that suffix.
	failNextAuth int
	failPath     string
	// retryAfterHeader, when non-empty, is set on the failing responses.
	retryAfterHeader string
	title            string
	watermark        int64

	requests map[string]int
	times    map[string][]time.Time
	feeds    map[chan string]struct{}
	logs     map[chan string]struct{}
	// logAttaches counts session log streams that have attached, so a test
	// can wait for a fresh attach after a resync before publishing.
	logAttaches int
	logSpy      chan string
	logExit     chan string
	// feedGreeting, when set, is the frame the feed pushes the moment it
	// opens, the way a live server does.
	feedGreeting string
}

func newFakeConnServer() *fakeConnServer {
	return &fakeConnServer{
		protocol:     protocol.ProtocolVersion,
		fingerprint:  protocol.FormatFingerprint(connPin),
		capabilities: []string{protocol.CapabilityWorktrees, protocol.CapabilityMCP},
		minClient:    protocol.MinClientVersion,
		requests:     map[string]int{},
		times:        map[string][]time.Time{},
		feeds:        map[chan string]struct{}{},
		logs:         map[chan string]struct{}{},
	}
}

func (f *fakeConnServer) hits(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[path]
}

// hitTimes returns when each request to the path arrived.
func (f *fakeConnServer) hitTimes(path string) []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.times[path]...)
}

func (f *fakeConnServer) hitPaths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	paths := make([]string, 0, len(f.requests))
	for path := range f.requests {
		paths = append(paths, path)
	}
	return paths
}

// failAuth makes the next n responses to paths ending in suffix answer with
// status. An empty suffix matches every authenticated path.
func (f *fakeConnServer) failAuth(n int, status int, suffix string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNextAuth = n
	f.failPath = suffix
	f.apiStatus = status
	f.retryAfterHeader = ""
}

// commit advances the server's durable state without notifying live streams.
func (f *fakeConnServer) commit(title string, watermark int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.title, f.watermark = title, watermark
}

// publishLog sends one frame to every attached session log.
//
// The sends happen with the lock released: a log's reader takes f.mu again
// after it consumes a frame (to read the spy), so holding the lock across a
// send that a full buffer has blocked is a deadlock. Collecting the channels
// first keeps the snapshot consistent while letting the readers run.
func (f *fakeConnServer) publishLog(envelope protocol.EventEnvelope) {
	frame := sseFrame(envelope)
	f.mu.Lock()
	logs := make([]chan string, 0, len(f.logs))
	for log := range f.logs {
		logs = append(logs, log)
	}
	f.mu.Unlock()
	for _, log := range logs {
		log <- frame
	}
}

// streamCount reports how many streams of each kind are attached.
func (f *fakeConnServer) streamCount() (feeds int, logs int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.feeds), len(f.logs)
}

// logAttachCount reports how many session log streams have attached.
func (f *fakeConnServer) logAttachCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.logAttaches
}

// dropFeeds ends every attached global feed, the way a dropping connection
// does.
func (f *fakeConnServer) dropFeeds() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for feed := range f.feeds {
		close(feed)
		delete(f.feeds, feed)
	}
}

// dropLogs ends every attached session log.
func (f *fakeConnServer) dropLogs() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for log := range f.logs {
		close(log)
		delete(f.logs, log)
	}
}

func (f *fakeConnServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	f.mu.Lock()
	f.requests[r.URL.Path]++
	f.times[r.URL.Path] = append(f.times[r.URL.Path], now)
	metaStatus, apiStatus, retryAfter := f.metaStatus, f.apiStatus, f.retryAfterHeader
	fail := f.failNextAuth > 0 &&
		(f.failPath == "" || strings.HasSuffix(r.URL.Path, f.failPath))
	if fail {
		f.failNextAuth--
	}
	meta := fakeMeta{
		protocolVersion: f.protocol,
		fingerprint:     f.fingerprint,
		capabilities:    f.capabilities,
		minClient:       f.minClient,
	}
	title, watermark := f.title, f.watermark
	f.mu.Unlock()

	if metaStatus != 0 && r.URL.Path == "/meta" {
		writeError(w, metaStatus, retryAfter)
		return
	}
	if r.URL.Path == "/meta" {
		writeJSON(w, http.StatusOK, meta)
		return
	}
	if fail {
		writeError(w, apiStatus, retryAfter)
		return
	}

	switch {
	case r.URL.Path == "/api/v1/workspaces":
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{map[string]any{
			"id": watchWorkspace, "root": "/repo", "name": "repo", "revision": 1, "created": 1,
		}}})
	case r.URL.Path == "/api/v1/sessions":
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{map[string]any{
			"id": watchSession, "workspaceID": watchWorkspace, "directory": "/repo",
			"title": title, "status": "idle", "created": 1, "updated": 1,
		}}})
	case strings.HasSuffix(r.URL.Path, "/sync"):
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session": map[string]any{
				"id": watchSession, "workspaceID": watchWorkspace, "directory": "/repo",
				"title": title, "status": "idle", "created": 1, "updated": 1,
			},
			"watermark": watermark,
			"messages":  []any{},
			"inbox":     []any{},
			"questions": []any{},
			"todos":     []any{},
		})
	case strings.HasSuffix(r.URL.Path, "/permissions"):
		writeJSON(w, http.StatusOK, map[string]any{"requests": []any{}})
	case r.URL.Path == "/api/v1/events":
		f.streamFeed(w, r)
	case strings.HasSuffix(r.URL.Path, "/log"):
		f.streamLog(w, r)
	default:
		http.NotFound(w, r)
	}
}

// streamFeed attaches the volatile global feed. It starts live and never
// replays.
func (f *fakeConnServer) streamFeed(w http.ResponseWriter, r *http.Request) {
	events := make(chan string, 16)
	f.mu.Lock()
	f.feeds[events] = struct{}{}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.feeds, events)
		f.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	f.mu.Lock()
	greeting := f.feedGreeting
	f.mu.Unlock()
	if greeting != "" {
		writeFrame(w, greeting)
	}
	w.(http.Flusher).Flush()
	for {
		select {
		case frame, ok := <-events:
			if !ok {
				return
			}
			writeFrame(w, frame)
		case <-r.Context().Done():
			return
		}
	}
}

// streamLog attaches a session's durable log: it replays nothing and closes
// with one log.synced watermark, then follows live events.
func (f *fakeConnServer) streamLog(w http.ResponseWriter, r *http.Request) {
	events := make(chan string, 16)
	f.mu.Lock()
	f.logs[events] = struct{}{}
	f.logAttaches++
	watermark := f.watermark
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.logs, events)
		f.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	writeFrame(w, sseFrame(control(protocol.EventLogSynced, map[string]any{"watermark": watermark})))
	exit := func(why string) {
		f.mu.Lock()
		sink := f.logExit
		f.mu.Unlock()
		if sink != nil {
			select {
			case sink <- why:
			default:
			}
		}
	}
	for {
		select {
		case frame, ok := <-events:
			if !ok {
				exit("channel closed")
				return
			}
			writeFrame(w, frame)
			f.mu.Lock()
			spy := f.logSpy
			f.mu.Unlock()
			if spy != nil {
				spy <- frame
			}
		case <-r.Context().Done():
			exit("request context done")
			return
		}
	}
}

// fakeMeta carries the /meta body fields a test can tune.
type fakeMeta struct {
	protocolVersion string
	fingerprint     string
	capabilities    []string
	minClient       string
}

func (m fakeMeta) MarshalJSON() ([]byte, error) {
	capabilities := m.capabilities
	if capabilities == nil {
		capabilities = []string{}
	}
	return json.Marshal(map[string]any{
		"protocolVersion":    m.protocolVersion,
		"minClientVersion":   m.minClient,
		"eventSchemaVersion": protocol.EventSchemaVersion,
		"capabilities":       capabilities,
		"serverVersion":      "test",
		"fingerprint":        m.fingerprint,
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, retryAfter string) {
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	code := "try_later"
	if status == http.StatusUnauthorized {
		code = "unauthorized"
	}
	_, _ = fmt.Fprintf(w,
		`{"error":{"type":"api","code":%q,"message":"no","status":%d}}`, code, status)
}

// newConn builds a connection over a scripted server and records every hook
// delivery. Fast backoff keeps retry tests quick; stop ends the connection.
func newConn(t *testing.T, fake *fakeConnServer, configure func(*clientkit.ConnectionConfig)) (*clientkit.Connection, *connHooks, func()) {
	t.Helper()

	hooks := newConnHooks()
	cfg := clientkit.ConnectionConfig{
		Endpoint:    "http://artemis.invalid",
		Pin:         connPin,
		Tokens:      clientkit.StaticToken("test-token"),
		Transport:   clientkit.NewHandlerTransport(fake),
		BackoffBase: 20 * time.Millisecond,
		BackoffMax:  100 * time.Millisecond,
		LiveReset:   200 * time.Millisecond,
		Hooks:       hooks.hookSet(),
	}
	if configure != nil {
		configure(&cfg)
	}
	conn, err := clientkit.NewConnection(cfg)
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	stop := func() { _ = conn.Close() }
	t.Cleanup(stop)
	return conn, hooks, stop
}

// mustConnect focuses one session and connects, returning once the machine is
// live.
func mustConnect(t *testing.T, conn *clientkit.Connection, hooks *connHooks, focus ...protocol.ID) {
	t.Helper()
	if len(focus) > 0 {
		conn.SetFocus(focus)
	}
	_ = conn.Connect()
	awaitState(t, &hooks.states, clientkit.StateLive)
}

func TestConnectionConnectsThroughTheDocumentedStates(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	conn, hooks, _ := newConn(t, fake, nil)
	if conn.State() != clientkit.StateDisconnected {
		t.Fatalf("new connection state = %s, want disconnected", conn.State())
	}
	mustConnect(t, conn, hooks, watchSession)

	got := hooks.states.states()
	// The machine starts disconnected; the hook reports the transitions out
	// of it. Failures may add states between them, so the check is on
	// subsequence membership.
	want := []clientkit.State{
		clientkit.StateConnecting, clientkit.StateAuthenticating,
		clientkit.StateSyncing, clientkit.StateLive,
	}
	if !subsequence(got, want) {
		t.Errorf("states = %v, want the documented sequence %v as a subsequence", got, want)
	}
	if conn.State() != clientkit.StateLive || conn.Err() != nil {
		t.Errorf("state = %s err = %v, want live with no error", conn.State(), conn.Err())
	}
	if meta := conn.Meta(); meta.ProtocolVersion != protocol.ProtocolVersion {
		t.Errorf("Meta() = %+v, want the server's metadata", meta)
	}
	if !conn.Has(protocol.CapabilityWorktrees) || conn.Has("absent") {
		t.Error("Has() does not reflect the advertised capabilities")
	}

	workspaces, summaries, syncs, _, sessionEvents := hooks.snapshot()
	if workspaces != 1 || summaries != 1 {
		t.Errorf("workspaces = %d, summaries = %d, want one of each", workspaces, summaries)
	}
	if syncs != 1 {
		t.Errorf("sync reads = %d, want 1 for the focused session", syncs)
	}
	if sessionEvents == 0 {
		t.Error("no ledger events delivered for the focused session")
	}
	sync := hooks.syncs[0]
	if sync.Watermark != 0 || sync.Session.ID != protocol.ID(watchSession) {
		t.Errorf("sync read = %+v, want the focused session at watermark 0", sync)
	}
}

// subsequence reports whether want appears in got in order.
func subsequence(got, want []clientkit.State) bool {
	next := 0
	for _, state := range got {
		if next < len(want) && state == want[next] {
			next++
		}
	}
	return next == len(want)
}

func TestConnectionAuthFailureIsTerminalWithoutRetry(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	fake.mu.Lock()
	fake.metaStatus = http.StatusUnauthorized
	fake.mu.Unlock()

	conn, hooks, _ := newConn(t, fake, nil)
	_ = conn.Connect()

	last := awaitState(t, &hooks.states, clientkit.StateUnauthorized)
	var api *clientkit.APIError
	if !errors.As(last.err, &api) || api.Status != http.StatusUnauthorized {
		t.Fatalf("terminal error = %v, want the 401 APIError", last.err)
	}

	// A terminal failure never auto-retries: the handshake is not attempted
	// again while the machine waits for the app.
	time.Sleep(300 * time.Millisecond)
	if got := fake.hits("/meta"); got != 1 {
		t.Errorf("/meta hit %d times, want 1: a terminal failure must not retry", got)
	}
	if conn.State() != clientkit.StateUnauthorized {
		t.Errorf("state = %s, want unauthorized", conn.State())
	}
}

func TestConnectionVersionMismatchIsTerminalWithoutRetry(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	fake.mu.Lock()
	fake.protocol = "2.0"
	fake.mu.Unlock()

	conn, hooks, _ := newConn(t, fake, nil)
	_ = conn.Connect()

	awaitState(t, &hooks.states, clientkit.StateIncompatible)
	time.Sleep(300 * time.Millisecond)
	if got := fake.hits("/meta"); got != 1 {
		t.Errorf("/meta hit %d times, want 1: an incompatible server must not retry", got)
	}
	var incompatible *clientkit.IncompatibleError
	if !errors.As(conn.Err(), &incompatible) {
		t.Fatalf("Err() = %v, want *IncompatibleError", conn.Err())
	}
}

func TestConnectionRequiredCapabilityMissingIsTerminal(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	fake.mu.Lock()
	fake.capabilities = []string{protocol.CapabilityWorktrees}
	fake.mu.Unlock()

	conn, hooks, _ := newConn(t, fake, func(cfg *clientkit.ConnectionConfig) {
		cfg.RequiredCapabilities = []string{protocol.CapabilityMCP}
	})
	_ = conn.Connect()

	awaitState(t, &hooks.states, clientkit.StateIncompatible)
	time.Sleep(300 * time.Millisecond)
	if got := fake.hits("/meta"); got != 1 {
		t.Errorf("/meta hit %d times, want 1: a missing required capability must not retry", got)
	}
	paths := fake.hitPaths()
	for _, path := range paths {
		if strings.HasPrefix(path, "/api/v1/") {
			t.Errorf("authenticated endpoint %s was called after a failed handshake", path)
		}
	}
}

func TestConnectionFingerprintMismatchIsTerminal(t *testing.T) {
	t.Parallel()

	// A direct connection checks the fingerprint /meta reports against the
	// pin as well as the certificate it presented.
	identity, err := tlsutil.LoadOrCreate(t.TempDir(), []string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	wrong := [32]byte{0x02}
	fake := newFakeConnServer()
	fake.mu.Lock()
	fake.fingerprint = protocol.FormatFingerprint(wrong)
	fake.mu.Unlock()
	ts := httptest.NewUnstartedServer(fake)
	ts.TLS = identity.ServerConfig()
	ts.StartTLS()
	t.Cleanup(ts.Close)

	hooks := newConnHooks()
	conn, err := clientkit.NewConnection(clientkit.ConnectionConfig{
		Endpoint:    ts.URL,
		Pin:         identity.Pin(),
		Tokens:      clientkit.StaticToken("test-token"),
		BackoffBase: 20 * time.Millisecond,
		BackoffMax:  100 * time.Millisecond,
		Hooks:       hooks.hookSet(),
	})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.Connect()

	last := awaitState(t, &hooks.states, clientkit.StateTLSMismatch)
	var pin *clientkit.PinMismatchError
	if !errors.As(last.err, &pin) {
		t.Fatalf("terminal error = %v, want *PinMismatchError", last.err)
	}
	if !strings.Contains(pin.Error(), "re-pair") && !strings.Contains(pin.Error(), "mismatch") {
		t.Errorf("error = %q, want a mismatch message", pin.Error())
	}
	// A terminal failure never auto-retries.
	time.Sleep(300 * time.Millisecond)
	if got := fake.hits("/meta"); got != 1 {
		t.Errorf("/meta hit %d times, want 1: a pin mismatch must not retry", got)
	}
}

// TestConnectionRetriesServerFailureWithBackoff: an unavailable server is
// retried on the schedule until it recovers, with real waits between the
// attempts — no busy loop.
func TestConnectionRetriesServerFailureWithBackoff(t *testing.T) {
	t.Parallel()

	const base = 20 * time.Millisecond
	fake := newFakeConnServer()
	// Fail the workspace list of the first two attempts; the third succeeds.
	fake.failAuth(2, http.StatusServiceUnavailable, "/api/v1/workspaces")
	conn, hooks, _ := newConn(t, fake, func(cfg *clientkit.ConnectionConfig) {
		cfg.BackoffBase = base
		cfg.BackoffMax = 100 * time.Millisecond
	})
	mustConnect(t, conn, hooks, watchSession)

	times := fake.hitTimes("/meta")
	if len(times) != 3 {
		t.Fatalf("/meta attempted %d times, want 3 (two failures then success)", len(times))
	}
	// Equal jitter keeps every wait at or above half the exponential delay,
	// so no two attempts may be closer than base/2.
	for i := 1; i < len(times); i++ {
		if gap := times[i].Sub(times[i-1]); gap < base/2 {
			t.Errorf("attempts %d and %d are %s apart, want at least %s", i-1, i, gap, base/2)
		}
	}
	if conn.State() != clientkit.StateLive {
		t.Errorf("state = %s, want live after recovery", conn.State())
	}
	offline := 0
	for _, state := range hooks.states.states() {
		if state == clientkit.StateServerOffline {
			offline++
		}
	}
	if offline == 0 {
		t.Error("no server_offline state reported between the attempts")
	}
}

// TestConnectionForegroundCutsTheBackoff: the wait before a retry is cut when
// the app comes to the foreground, and NetworkOnline cuts it the same way.
func TestConnectionForegroundCutsTheBackoff(t *testing.T) {
	t.Parallel()

	for name, trigger := range map[string]func(*clientkit.Connection){
		"foreground":     (*clientkit.Connection).Foreground,
		"network-online": (*clientkit.Connection).NetworkOnline,
	} {
		trigger := trigger
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			const base = 2 * time.Second
			fake := newFakeConnServer()
			// Fail the first two attempts' workspace lists.
			fake.failAuth(2, http.StatusServiceUnavailable, "/api/v1/workspaces")
			conn, hooks, _ := newConn(t, fake, func(cfg *clientkit.ConnectionConfig) {
				cfg.BackoffBase = base
				cfg.BackoffMax = 30 * time.Second
			})
			go func() { _ = conn.Connect() }()

			// Each cut fires the pending attempt at once. Two cuts make the
			// third attempt happen long before its scheduled wait would.
			time.Sleep(300 * time.Millisecond)
			trigger(conn)
			time.Sleep(300 * time.Millisecond)
			trigger(conn)
			awaitState(t, &hooks.states, clientkit.StateLive)

			times := fake.hitTimes("/meta")
			if len(times) != 3 {
				t.Fatalf("/meta attempted %d times, want 3", len(times))
			}
			if gap := times[2].Sub(times[1]); gap >= base/2 {
				t.Errorf("the cut attempt came %s after the second, want sooner than %s", gap, base/2)
			}
		})
	}
}

// TestConnectionScheduleResetsAfterLivingLongEnough: a failure after a long
// enough live period starts the schedule over from the first delay.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestConnectionScheduleResetsAfterLivingLongEnough(t *testing.T) {
	t.Parallel()

	const base = time.Second
	fake := newFakeConnServer()
	// Attempts one and two fail; attempt three connects.
	fake.failAuth(2, http.StatusServiceUnavailable, "/api/v1/workspaces")

	// Record /meta request dispatch times on the client inside RoundTrip, not
	// on the server, so timing reflects retry waits rather than handler queue.
	var timesMu sync.Mutex
	var metaTimes []time.Time
	conn, hooks, _ := newConn(t, fake, func(cfg *clientkit.ConnectionConfig) {
		inner := cfg.Transport
		cfg.Transport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/meta") {
				timesMu.Lock()
				metaTimes = append(metaTimes, time.Now())
				timesMu.Unlock()
			}
			return inner.RoundTrip(r)
		})
		cfg.BackoffBase = base
		cfg.BackoffMax = 30 * time.Second
		cfg.LiveReset = 50 * time.Millisecond
	})
	mustConnect(t, conn, hooks)
	// nextRetryDelay resets only when time since livedSince >= LiveReset at the
	// next non-terminal failure. Suspend+Resume in-memory takes only ~10ms, so
	// explicitly live past LiveReset before suspending; otherwise reset=false.
	time.Sleep(80 * time.Millisecond)

	// Fail TWO requests after resume so two resumed backoff waits are measured.
	// With reset, retry 1 draws from attempt 0 ([0.5,1.0]*base) and retry 2 from
	// attempt 1 ([0.75,1.5]*base): sum in [1.25,2.5]*base.
	// Without reset, they draw from attempt 2 ([1.125,2.25]*base) and attempt 3
	// ([1.6875,3.375]*base): sum in [2.8125,5.625]*base. The ranges are disjoint.
	fake.failAuth(2, http.StatusServiceUnavailable, "/api/v1/workspaces")
	conn.Suspend()
	awaitState(t, &hooks.states, clientkit.StateSuspended)
	conn.Resume()
	awaitOccurrence(t, &hooks.states, clientkit.StateLive, 2)

	timesMu.Lock()
	times := append([]time.Time(nil), metaTimes...)
	timesMu.Unlock()
	if len(times) != 6 {
		t.Fatalf("/meta attempted %d times, want 6 (two initial failures + initial success + two resumed failures + resumed success); states: %v", len(times), hooks.states.states())
	}
	resumedSum := times[4].Sub(times[3]) + times[5].Sub(times[4])
	threshold := time.Duration(2.65 * float64(base))
	if resumedSum >= threshold {
		t.Errorf("sum of two resumed retries = %s (%s + %s), want schedule reset (under %s; unreset minimum is %s)",
			resumedSum, times[4].Sub(times[3]), times[5].Sub(times[4]), threshold, time.Duration(2.8125*float64(base)))
	}
}

// TestConnectionHonorsServerRetryAfter: a server that asks to be left alone
// is left alone at least that long.
func TestConnectionHonorsServerRetryAfter(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	fake.mu.Lock()
	fake.metaStatus = http.StatusTooManyRequests
	fake.retryAfterHeader = "1"
	fake.mu.Unlock()
	// After two refusals the fake stops refusing, so the machine can finish.
	go func() {
		for i := 0; i < 200 && fake.hits("/meta") < 2; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		fake.mu.Lock()
		fake.metaStatus = 0
		fake.mu.Unlock()
	}()

	conn, hooks, _ := newConn(t, fake, func(cfg *clientkit.ConnectionConfig) {
		cfg.BackoffBase = 10 * time.Millisecond
	})
	mustConnect(t, conn, hooks, watchSession)

	times := fake.hitTimes("/meta")
	if len(times) < 2 {
		t.Fatalf("/meta attempted %d times, want at least 2", len(times))
	}
	for i := 1; i < len(times); i++ {
		// Every retry after a 429 with Retry-After: 1 waits at least a
		// second, whatever the schedule would have said.
		if gap := times[i].Sub(times[i-1]); gap < time.Second {
			t.Errorf("retry %d came %s after the previous attempt, want at least 1s", i, gap)
		}
	}
}

// trace records one hook delivery or state change in real-time order.
type trace struct {
	mu      sync.Mutex
	entries []string
}

func (t *trace) add(entry string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entries = append(t.entries, entry)
}

func (t *trace) lines() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.entries...)
}

// indexOf returns the first index of an entry, or -1.
func (t *trace) indexOf(entry string) int {
	for i, line := range t.lines() {
		if line == entry {
			return i
		}
	}
	return -1
}

// slowPathTransport delays one request path so a test controls how long a
// read stays in flight while another goroutine delivers events.
type slowPathTransport struct {
	base   http.RoundTripper
	suffix string
	delay  time.Duration
}

func (t slowPathTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasSuffix(req.URL.Path, t.suffix) {
		time.Sleep(t.delay)
	}
	return t.base.RoundTrip(req)
}

// TestConnectionBuffersTheFastPathUntilTheListsLand: events the global feed
// carries during the initial sync are buffered and delivered before the
// workspace and summary lists, so a snapshot always supersedes the events
// before it.
func TestConnectionBuffersTheFastPathUntilTheListsLand(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	tr := &trace{}
	hooks := newConnHooks()
	// The feed pushes an event the moment it opens, while the machine is
	// still in its handshake: the event can only reach the hook through the
	// initial-sync buffer.
	fake.mu.Lock()
	fake.feedGreeting = sseFrame(control(protocol.EventSessionRenamed, map[string]any{"title": "early"}))
	fake.mu.Unlock()
	base := hooks.hookSet()
	base.OnWorkspaces = func(ctx context.Context, list *protocol.WorkspaceList) {
		tr.add("workspaces")
		hooks.addWorkspaces(list)
	}
	base.OnSummaries = func(ctx context.Context, list *protocol.SessionList) {
		tr.add("summaries")
		hooks.addSummaries(list)
	}
	base.OnEvent = func(ctx context.Context, envelope protocol.EventEnvelope) {
		tr.add("event:" + envelope.Type)
		hooks.addEvent(envelope)
	}
	base.OnState = func(from, to clientkit.State, err error) {
		tr.add("state:" + string(to))
		hooks.states.record(from, to, err)
	}
	base.OnSync = func(ctx context.Context, sync *protocol.SessionSync) {
		tr.add("sync")
		hooks.addSync(sync)
	}

	cfg := clientkit.ConnectionConfig{
		Endpoint: "http://artemis.invalid",
		Pin:      connPin,
		Tokens:   clientkit.StaticToken("test-token"),
		// Hold the first list read open so the feed's greeting is read and
		// buffered before the lists land, whatever the scheduler does.
		Transport: slowPathTransport{
			base:   clientkit.NewHandlerTransport(fake),
			suffix: "/api/v1/workspaces",
			delay:  100 * time.Millisecond,
		},
		BackoffBase: 20 * time.Millisecond,
		BackoffMax:  100 * time.Millisecond,
		Hooks:       base,
	}
	conn, err := clientkit.NewConnection(cfg)
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	conn.SetFocus([]protocol.ID{watchSession})
	_ = conn.Connect()
	awaitState(t, &hooks.states, clientkit.StateLive)

	lines := tr.lines()
	eventAt, workspacesAt := tr.indexOf("event:session.renamed"), tr.indexOf("workspaces")
	if eventAt < 0 || workspacesAt < 0 || eventAt > workspacesAt {
		t.Errorf("delivery order = %v, want the buffered event before the workspace list", lines)
	}
}

// TestConnectionFeedDropIsDegradedAndTheLedgerKeepsFlowing: the global feed
// is the fast path; when it drops the connection degrades while the per
// session ledger keeps delivering, and the feed's own retry restores live.
func TestConnectionFeedDropIsDegradedAndTheLedgerKeepsFlowing(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	conn, hooks, _ := newConn(t, fake, nil)
	mustConnect(t, conn, hooks, watchSession)

	fake.dropFeeds()
	awaitState(t, &hooks.states, clientkit.StateDegraded)

	// The ledger is the source of truth: a durable event still flows.
	fake.publishLog(durable(1, 1))
	deadline := time.Now().Add(testWaitTimeout)
	for {
		hooks.mu.Lock()
		got := len(hooks.session[protocol.ID(watchSession)])
		hooks.mu.Unlock()
		if got > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the ledger did not deliver while the connection was degraded")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// The feed's retry reattaches without a full reconnect.
	awaitOccurrence(t, &hooks.states, clientkit.StateLive, 2)
	if conn.State() != clientkit.StateLive || conn.Err() != nil {
		t.Errorf("state = %s err = %v, want live with no error", conn.State(), conn.Err())
	}
}

// TestConnectionFeedThatCannotReattachLeavesDegraded: degraded is for a feed
// its retry loop is working on. After a few consecutive failed reattaches the
// server is gone; the connection must report that and reconnect as a whole,
// instead of displaying degraded against a dead server forever.
func TestConnectionFeedThatCannotReattachLeavesDegraded(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	conn, hooks, _ := newConn(t, fake, nil)
	mustConnect(t, conn, hooks, watchSession)

	// The feed drops and every reattach is refused with a retryable 500.
	fake.failAuth(1<<20, http.StatusInternalServerError, "/api/v1/events")
	fake.dropFeeds()

	failure := awaitState(t, &hooks.states, clientkit.StateServerOffline)
	if failure.err == nil {
		t.Fatal("the failure state carries no error")
	}
	if state := conn.State(); state == clientkit.StateDegraded {
		t.Errorf("state = %s, want the connection out of degraded", state)
	}
	// The failed fast path now retries the whole connection, not just the feed.
	awaitOccurrence(t, &hooks.states, clientkit.StateConnecting, 2)
	// The state moves before the attempt reads /meta, so wait for the read
	// rather than sampling the counter the moment connecting is reported.
	deadline := time.Now().Add(testWaitTimeout)
	for fake.hits("/meta") < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("/meta attempted %d times, want a full reconnect", fake.hits("/meta"))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestConnectionGapForcesResync: a gap in a focused session's ledger forces a
// fresh sync read and attach instead of applying a hole.
func TestConnectionGapForcesResync(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	conn, hooks, _ := newConn(t, fake, nil)
	mustConnect(t, conn, hooks, watchSession)
	attaches := fake.logAttachCount()

	fake.publishLog(durable(1, 1))
	// Sequence 2 never arrives over the stream: the ledger cannot be trusted.
	fake.commit("second", 2)
	fake.publishLog(durable(3, 1))

	deadline := time.Now().Add(testWaitTimeout)
	for {
		hooks.mu.Lock()
		syncs := len(hooks.syncs)
		watermark := int64(-1)
		if syncs > 1 {
			watermark = hooks.syncs[len(hooks.syncs)-1].Watermark
		}
		hooks.mu.Unlock()
		if syncs > 1 && watermark == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("sync reads after the gap = %d, last watermark %d, want a resync at watermark 2", syncs, watermark)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// OnSync runs before the watcher reattaches the ledger; wait for the new
	// stream so the event below lands on it rather than the closing one.
	for fake.logAttachCount() <= attaches {
		if time.Now().After(deadline) {
			t.Fatal("the session did not reattach its ledger after the resync")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// The stream continues from the resync without replaying the gap.
	fake.publishLog(durable(3, 1))
	deadline = time.Now().Add(testWaitTimeout)
	for {
		hooks.mu.Lock()
		envelopes := hooks.session[protocol.ID(watchSession)]
		hooks.mu.Unlock()
		found := false
		for _, envelope := range envelopes {
			if meta, ok := envelope.Durable.Get(); ok && meta.Seq == 3 {
				found = true
			}
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the session did not resume from the resync watermark")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestConnectionUnknownSessionMarksListStale: a focused session the server no
// longer knows is marked stale and the summary list is refreshed.
func TestConnectionUnknownSessionMarksListStale(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	fake.failAuth(1, http.StatusNotFound, "/sync")
	conn, hooks, _ := newConn(t, fake, nil)
	mustConnect(t, conn, hooks, watchSession)

	reason, ok := hooks.stale[protocol.ID(watchSession)]
	if !ok {
		t.Fatal("the unknown session was not marked stale")
	}
	var api *clientkit.APIError
	if !errors.As(reason, &api) || api.Status != http.StatusNotFound {
		t.Errorf("stale reason = %v, want the 404 APIError", reason)
	}
	hooks.mu.Lock()
	summaries := len(hooks.summaries)
	hooks.mu.Unlock()
	if summaries != 2 {
		t.Errorf("summary lists delivered = %d, want 2 (initial plus the stale refresh)", summaries)
	}
}

// TestConnectionUnknownVersionMarksSessionStale: a known event type at a
// version this build cannot interpret ends the ledger; the session is stale
// and is not followed again.
func TestConnectionUnknownVersionMarksSessionStale(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	conn, hooks, _ := newConn(t, fake, nil)
	mustConnect(t, conn, hooks, watchSession)

	fake.publishLog(durable(1, 9))
	deadline := time.Now().Add(testWaitTimeout)
	for {
		hooks.mu.Lock()
		reason, marked := hooks.stale[protocol.ID(watchSession)]
		syncs := len(hooks.syncs)
		hooks.mu.Unlock()
		if marked {
			var unknown *clientkit.UnknownEventVersionError
			if !errors.As(reason, &unknown) {
				t.Fatalf("stale reason = %v, want *UnknownEventVersionError", reason)
			}
			if unknown.Version != 9 {
				t.Errorf("stale version = %d, want 9", unknown.Version)
			}
			if syncs != 1 {
				t.Errorf("sync reads = %d, want 1: a stale session is not followed again", syncs)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the unknown version never marked the session stale")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestConnectionSuspendClosesStreamsAndResumeReconnects: suspension closes
// the feed and the ledgers; resuming reconnects and syncs the focused session.
func TestConnectionSuspendClosesStreamsAndResumeReconnects(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	conn, hooks, _ := newConn(t, fake, nil)
	mustConnect(t, conn, hooks, watchSession)

	conn.Suspend()
	awaitState(t, &hooks.states, clientkit.StateSuspended)
	if state := conn.State(); state != clientkit.StateSuspended {
		t.Errorf("State() = %s, want suspended", state)
	}
	// Every stream is closed.
	deadline := time.Now().Add(testWaitTimeout)
	for {
		feeds, logs := fake.streamCount()
		if feeds == 0 && logs == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("streams still attached after suspend: feeds %d, logs %d", feeds, logs)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// While suspended the server moves on.
	fake.commit("resumed", 2)
	conn.Resume()
	awaitOccurrence(t, &hooks.states, clientkit.StateLive, 2)

	hooks.mu.Lock()
	syncs := len(hooks.syncs)
	lastWatermark := int64(-1)
	if syncs > 0 {
		lastWatermark = hooks.syncs[syncs-1].Watermark
	}
	hooks.mu.Unlock()
	if syncs != 2 {
		t.Errorf("sync reads = %d, want 2 (initial plus the resume sync)", syncs)
	}
	if lastWatermark != 2 {
		t.Errorf("resume sync watermark = %d, want 2", lastWatermark)
	}
}

// TestConnectionCapabilityGate: endpoints behind an absent capability are
// never called.
func TestConnectionCapabilityGate(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	fake.mu.Lock()
	// Only MCP is advertised: worktrees is absent.
	fake.capabilities = []string{protocol.CapabilityMCP}
	fake.mu.Unlock()
	conn, hooks, _ := newConn(t, fake, nil)

	called := false
	ctx := context.Background()
	if err := conn.Gate(ctx, protocol.CapabilityWorktrees, func(context.Context) error {
		called = true
		return nil
	}); !errors.Is(err, clientkit.ErrCapabilityAbsent) {
		t.Fatalf("Gate without the capability = %v, want ErrCapabilityAbsent", err)
	}
	if called {
		t.Error("the gated call ran although the capability is absent")
	}

	mustConnect(t, conn, hooks)
	if conn.Has(protocol.CapabilityWorktrees) {
		t.Error("Has() reports an unadvertised capability")
	}
	if !conn.Has(protocol.CapabilityMCP) {
		t.Error("Has() does not report the advertised capability")
	}
	if err := conn.Gate(ctx, protocol.CapabilityMCP, func(context.Context) error {
		called = true
		return nil
	}); err != nil {
		t.Fatalf("Gate with the capability = %v, want nil", err)
	}
	if !called {
		t.Error("the gated call did not run although the capability is advertised")
	}
}

// TestConnectionSuccessClearsThePendingRetry: a Connect during a pending
// retry fires at once, and once it succeeds the old retry tick must not fire
// a second attempt while the connection is live.
func TestConnectionSuccessClearsThePendingRetry(t *testing.T) {
	t.Parallel()

	const base = 2 * time.Second
	fake := newFakeConnServer()
	// The first attempt fails on its workspace list.
	fake.failAuth(1, http.StatusServiceUnavailable, "/api/v1/workspaces")
	conn, hooks, _ := newConn(t, fake, func(cfg *clientkit.ConnectionConfig) {
		cfg.BackoffBase = base
		cfg.BackoffMax = 30 * time.Second
	})
	_ = conn.Connect()
	awaitState(t, &hooks.states, clientkit.StateServerOffline)

	// Connect again while the retry is pending: it fires at once, and this
	// time it succeeds.
	_ = conn.Connect()
	awaitOccurrence(t, &hooks.states, clientkit.StateLive, 1)

	// The stale tick from the first failure would land within the base
	// delay; give it every chance and require silence.
	time.Sleep(2500 * time.Millisecond)
	if got := fake.hits("/meta"); got != 2 {
		t.Errorf("/meta attempted %d times, want 2: a stale retry tick must not reconnect a live connection", got)
	}
	if state := conn.State(); state != clientkit.StateLive {
		t.Errorf("state = %s, want live", state)
	}
}

// TestConnectionTerminalParkClearsThePendingRetry: once an attempt parks the
// connection in a terminal state, the previous failure's retry tick must not
// start a new attempt on its own.
func TestConnectionTerminalParkClearsThePendingRetry(t *testing.T) {
	t.Parallel()

	const base = 2 * time.Second
	fake := newFakeConnServer()
	// The first attempt fails transiently.
	fake.failAuth(1, http.StatusServiceUnavailable, "/api/v1/workspaces")
	conn, hooks, _ := newConn(t, fake, func(cfg *clientkit.ConnectionConfig) {
		cfg.BackoffBase = base
		cfg.BackoffMax = 30 * time.Second
	})
	_ = conn.Connect()
	awaitState(t, &hooks.states, clientkit.StateServerOffline)

	// The next Connect is refused terminally.
	fake.failAuth(1, http.StatusUnauthorized, "/api/v1/workspaces")
	_ = conn.Connect()
	awaitState(t, &hooks.states, clientkit.StateUnauthorized)

	time.Sleep(2500 * time.Millisecond)
	if got := fake.hits("/meta"); got != 2 {
		t.Errorf("/meta attempted %d times, want 2: a parked connection must not retry on a stale tick", got)
	}
	if state := conn.State(); state != clientkit.StateUnauthorized {
		t.Errorf("state = %s, want unauthorized", state)
	}
}

// TestConnectionLiveTerminalFailureParksTheConnection: a feed reattach that
// is refused terminally while the connection is up parks the whole
// connection and is not retried again.
func TestConnectionLiveTerminalFeedFailureParksTheConnection(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	conn, hooks, _ := newConn(t, fake, nil)
	mustConnect(t, conn, hooks, watchSession)

	// The feed drops; every reattach is refused with 401.
	fake.failAuth(1<<20, http.StatusUnauthorized, "/api/v1/events")
	fake.dropFeeds()

	last := awaitState(t, &hooks.states, clientkit.StateUnauthorized)
	var api *clientkit.APIError
	if !errors.As(last.err, &api) || api.Status != http.StatusUnauthorized {
		t.Fatalf("terminal error = %v, want the 401 APIError", last.err)
	}
	if state := conn.State(); state != clientkit.StateUnauthorized {
		t.Errorf("state = %s, want unauthorized", state)
	}

	// A terminal stream failure is never retried: the event endpoint stays
	// quiet.
	deadline := time.Now().Add(500 * time.Millisecond)
	hits := fake.hits("/api/v1/events")
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		if got := fake.hits("/api/v1/events"); got != hits {
			t.Fatalf("/api/v1/events attempted %d times after parking, want %d", got, hits)
		}
	}
}

// TestConnectionLiveTerminalSessionFailureParksTheConnection: a ledger
// resync that is refused terminally while the connection is up parks the
// connection.
func TestConnectionLiveTerminalSessionFailureParksTheConnection(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	conn, hooks, _ := newConn(t, fake, nil)
	mustConnect(t, conn, hooks, watchSession)

	// The ledger drops; its resync sync read is refused with 401 forever.
	fake.failAuth(1<<20, http.StatusUnauthorized, "/sync")
	fake.dropLogs()

	last := awaitState(t, &hooks.states, clientkit.StateUnauthorized)
	var api *clientkit.APIError
	if !errors.As(last.err, &api) || api.Status != http.StatusUnauthorized {
		t.Fatalf("terminal error = %v, want the 401 APIError", last.err)
	}
	if state := conn.State(); state != clientkit.StateUnauthorized {
		t.Errorf("state = %s, want unauthorized", state)
	}
}

// TestConnectionMetaBlackHoleDoesNotStallTheMachine: a /meta that never
// answers cannot hold the machine in connecting forever; the request timeout
// ends it and the machine keeps cycling.
func TestConnectionMetaBlackHoleDoesNotStallTheMachine(t *testing.T) {
	t.Parallel()

	fake := newFakeConnServer()
	blocked := make(chan struct{})
	t.Cleanup(func() { close(blocked) })
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/meta" {
			<-blocked // a black-holed peer: the request never answers
			return
		}
		fake.ServeHTTP(w, r)
	})

	hooks := newConnHooks()
	cfg := clientkit.ConnectionConfig{
		Endpoint:       "http://artemis.invalid",
		Pin:            connPin,
		Tokens:         clientkit.StaticToken("test-token"),
		Transport:      clientkit.NewHandlerTransport(handler),
		RequestTimeout: 50 * time.Millisecond,
		BackoffBase:    20 * time.Millisecond,
		BackoffMax:     100 * time.Millisecond,
		Hooks:          hooks.hookSet(),
	}
	conn, err := clientkit.NewConnection(cfg)
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.Connect()

	awaitState(t, &hooks.states, clientkit.StateUnreachable)
	// The machine keeps cycling instead of waiting on a dead peer forever:
	// another attempt starts after the first one timed out.
	awaitOccurrence(t, &hooks.states, clientkit.StateConnecting, 2)
}
