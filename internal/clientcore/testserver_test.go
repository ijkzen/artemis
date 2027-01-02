package clientcore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// Fixture IDs shared by every clientcore test.
const (
	testWorkspace = "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	testSession   = "ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	testSession2  = "ses_0192f3a1-7b1c-7d2e-8f3a-123456789abc"
	testEvent     = "evt_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	testMessage   = "msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	testRequest   = "per_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	testQuestion  = "qst_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	testCall      = "call_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	testServer    = "aa" // a test-local server key; the core does not validate its shape
	testServer2   = "bb"
)

// testPin is the pin every clientcore test pairs with.
var testPin = [32]byte{0x02}

// fakeServer scripts every endpoint the client core reads, plus the global
// feed and the per-session durable logs. Tests drive projections through it
// and observe the core's own read API.
type fakeServer struct {
	mu           sync.Mutex
	capabilities []string

	workspaces  []protocol.Workspace
	sessions    []protocol.Session
	syncs       map[protocol.ID]*protocol.SessionSync
	permissions map[protocol.ID][]protocol.PermissionRequest
	questions   map[protocol.ID][]protocol.Question

	feeds map[chan string]struct{}
	logs  map[protocol.ID]map[chan string]struct{}

	// feedFail makes every feed attach answer 503, the way a downed server
	// answers a reconnecting feed.
	feedFail bool

	// posts records POST bodies by path suffix; answer scripts the status and
	// body the next POST to a suffix returns; holdPost blocks a suffix's
	// POSTs until the channel closes.
	posts  map[string][]string
	status map[string]int
	reply  map[string]string
	holds  map[string]chan struct{}
}

func newFakeServer() *fakeServer {
	return &fakeServer{
		capabilities: []string{protocol.CapabilityWorktrees, protocol.CapabilityMCP},
		syncs:        map[protocol.ID]*protocol.SessionSync{},
		permissions:  map[protocol.ID][]protocol.PermissionRequest{},
		questions:    map[protocol.ID][]protocol.Question{},
		feeds:        map[chan string]struct{}{},
		logs:         map[protocol.ID]map[chan string]struct{}{},
		posts:        map[string][]string{},
		status:       map[string]int{},
		reply:        map[string]string{},
		holds:        map[string]chan struct{}{},
	}
}

// setSync scripts one session's sync read.
func (f *fakeServer) setSync(id protocol.ID, sync *protocol.SessionSync) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncs[id] = sync
}

// setPermissions scripts one session's pending permission list.
func (f *fakeServer) setPermissions(id protocol.ID, list []protocol.PermissionRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.permissions[id] = list
}

// setQuestions scripts one session's pending question list.
func (f *fakeServer) setQuestions(id protocol.ID, list []protocol.Question) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.questions[id] = list
}

// setSummaries scripts the session list.
func (f *fakeServer) setSummaries(list []protocol.Session) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions = list
}

// publish sends a frame to the global feed.
func (f *fakeServer) publish(envelope protocol.EventEnvelope) {
	f.mu.Lock()
	frame := sseFrame(envelope)
	feeds := make([]chan string, 0, len(f.feeds))
	for feed := range f.feeds {
		feeds = append(feeds, feed)
	}
	f.mu.Unlock()
	for _, feed := range feeds {
		feed <- frame
	}
}

// publishLog sends a frame to one session's attached durable log.
func (f *fakeServer) publishLog(id protocol.ID, envelope protocol.EventEnvelope) {
	f.mu.Lock()
	frame := sseFrame(envelope)
	logs := make([]chan string, 0, len(f.logs[id]))
	for log := range f.logs[id] {
		logs = append(logs, log)
	}
	f.mu.Unlock()
	for _, log := range logs {
		log <- frame
	}
}

// publishBoth sends a frame to the feed and one session's log, the way a
// committed durable event reaches both.
func (f *fakeServer) publishBoth(id protocol.ID, envelope protocol.EventEnvelope) {
	f.mu.Lock()
	frame := sseFrame(envelope)
	feeds := make([]chan string, 0, len(f.feeds))
	for feed := range f.feeds {
		feeds = append(feeds, feed)
	}
	logs := make([]chan string, 0, len(f.logs[id]))
	for log := range f.logs[id] {
		logs = append(logs, log)
	}
	f.mu.Unlock()
	for _, feed := range feeds {
		feed <- frame
	}
	for _, log := range logs {
		log <- frame
	}
}

// postHits reports how many POSTs reached a path suffix.
func (f *fakeServer) postHits(suffix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.posts[suffix])
}

// lastPost returns the newest POST body for a path suffix.
func (f *fakeServer) lastPost(suffix string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	posts := f.posts[suffix]
	if len(posts) == 0 {
		return ""
	}
	return posts[len(posts)-1]
}

// answer scripts the status and body for POSTs whose path ends in the
// longest registered suffix that matches.
func (f *fakeServer) answer(suffix string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[suffix] = status
	f.reply[suffix] = body
}

// holdPost makes POSTs to a path suffix block until the channel closes, so a
// test controls exactly how long a command is in flight.
func (f *fakeServer) holdPost(suffix string, hold chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holds[suffix] = hold
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/meta" {
		f.mu.Lock()
		capabilities := f.capabilities
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"protocolVersion":    protocol.ProtocolVersion,
			"minClientVersion":   protocol.MinClientVersion,
			"eventSchemaVersion": protocol.EventSchemaVersion,
			"capabilities":       capabilities,
			"serverVersion":      "test",
			"fingerprint":        protocol.FormatFingerprint(testPin),
		})
		return
	}

	if r.Method == http.MethodPost {
		data, _ := io.ReadAll(r.Body)
		suffix := matchingSuffix(f.registeredSuffixes(), r.URL.Path)
		f.mu.Lock()
		f.posts[suffix] = append(f.posts[suffix], string(data))
		status, ok := f.status[suffix]
		body := f.reply[suffix]
		hold := f.holds[suffix]
		f.mu.Unlock()
		if hold != nil {
			<-hold
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeRaw(w, status, body)
		return
	}

	path := r.URL.Path
	switch {
	case path == "/api/v1/workspaces":
		f.mu.Lock()
		workspaces := f.workspaces
		if workspaces == nil {
			workspaces = []protocol.Workspace{}
		}
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"items": workspaces})
	case path == "/api/v1/sessions":
		f.mu.Lock()
		sessions := f.sessions
		if sessions == nil {
			sessions = []protocol.Session{}
		}
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"items": sessions})
	case path == "/api/v1/events":
		f.streamFeed(w, r)
	case strings.HasSuffix(path, "/sync"):
		id := protocol.ID(strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/sessions/"), "/sync"))
		f.mu.Lock()
		sync, ok := f.syncs[id]
		f.mu.Unlock()
		if !ok {
			writeErrorStatus(w, http.StatusNotFound, "session_not_found")
			return
		}
		writeJSON(w, http.StatusOK, sync)
	case strings.HasSuffix(path, "/permissions"):
		id := protocol.ID(strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/sessions/"), "/permissions"))
		f.mu.Lock()
		permissions := f.permissions[id]
		if permissions == nil {
			permissions = []protocol.PermissionRequest{}
		}
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"requests": permissions})
	case strings.HasSuffix(path, "/questions"):
		id := protocol.ID(strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/sessions/"), "/questions"))
		f.mu.Lock()
		questions := f.questions[id]
		if questions == nil {
			questions = []protocol.Question{}
		}
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"questions": questions})
	case strings.HasSuffix(path, "/log"):
		id := protocol.ID(strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/sessions/"), "/log"))
		f.mu.Lock()
		sync, ok := f.syncs[id]
		f.mu.Unlock()
		if !ok {
			writeErrorStatus(w, http.StatusNotFound, "session_not_found")
			return
		}
		f.streamLog(w, r, id, sync.Watermark)
	default:
		http.NotFound(w, r)
	}
}

// failEverything drops every attached feed and fails their reconnects, the
// way a server outage after a working connection does.
func (f *fakeServer) failEverything() {
	f.mu.Lock()
	for feed := range f.feeds {
		close(feed)
		delete(f.feeds, feed)
	}
	f.feedFail = true
	f.mu.Unlock()
}

// recover ends the outage: reconnects succeed again.
func (f *fakeServer) recover() {
	f.mu.Lock()
	f.feedFail = false
	f.mu.Unlock()
}

// streamFeed attaches the global feed. It starts live and never replays.
func (f *fakeServer) streamFeed(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	failing := f.feedFail
	f.mu.Unlock()
	if failing {
		writeErrorStatus(w, http.StatusServiceUnavailable, "try_later")
		return
	}
	events := make(chan string, 64)
	f.mu.Lock()
	f.feeds[events] = struct{}{}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.feeds, events)
		f.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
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

// streamLog attaches one session's durable log: nothing replays, one
// log.synced names the attach watermark, then it follows live events.
func (f *fakeServer) streamLog(w http.ResponseWriter, r *http.Request, id protocol.ID, watermark int64) {
	events := make(chan string, 64)
	f.mu.Lock()
	if f.logs[id] == nil {
		f.logs[id] = map[chan string]struct{}{}
	}
	f.logs[id][events] = struct{}{}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.logs[id], events)
		f.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	writeFrame(w, sseFrame(controlEvent(protocol.EventLogSynced, map[string]any{"watermark": watermark}, id)))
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

// registeredSuffixes lists the scripted POST suffixes, longest first.
func (f *fakeServer) registeredSuffixes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.status))
	for suffix := range f.status {
		out = append(out, suffix)
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// matchingSuffix picks the longest scripted suffix that matches the path.
func matchingSuffix(suffixes []string, path string) string {
	for _, suffix := range suffixes {
		if strings.HasSuffix(path, suffix) {
			return suffix
		}
	}
	return pathSuffix(path)
}

func pathSuffix(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i:]
	}
	return path
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeRaw(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func writeErrorStatus(w http.ResponseWriter, status int, code string) {
	writeRaw(w, status, fmt.Sprintf(
		`{"error":{"type":"api","code":%q,"message":"no","status":%d}}`, code, status))
}

func writeFrame(w http.ResponseWriter, frame string) {
	_, _ = io.WriteString(w, frame)
	w.(http.Flusher).Flush()
}

func sseFrame(envelope protocol.EventEnvelope) string {
	e := new(jx.Encoder)
	envelope.Encode(e)
	return "data: " + string(e.Bytes()) + "\n\n"
}

// testEventSeq makes each fixture event's ID unique, as the server's
// NewTransientEvent does for every transient event it publishes.
var testEventSeq atomic.Uint64

// controlEvent builds a stream-local envelope that is not in the durable log.
func controlEvent(eventType string, data any, session protocol.ID) protocol.EventEnvelope {
	raw, _ := json.Marshal(data)
	return protocol.EventEnvelope{
		ID:        protocol.ID(fmt.Sprintf("evt_test_%d", testEventSeq.Add(1))),
		Created:   1,
		Type:      eventType,
		Data:      raw,
		SessionID: protocol.NewOptID(session),
	}
}

// durableEvent builds a durable envelope for a session at a sequence and
// version.
func durableEvent(eventType string, data any, session protocol.ID, seq, version int64) protocol.EventEnvelope {
	envelope := controlEvent(eventType, data, session)
	envelope.Durable = protocol.NewOptDurableEventMeta(protocol.DurableEventMeta{
		AggregateID: session, Seq: seq, Version: version,
	})
	return envelope
}

// newCore builds a core with one attached server.
func newCore(t *testing.T, fake *fakeServer, tune func(*clientcore.CoreConfig)) (*clientcore.Core, *clientcore.ServerCore) {
	t.Helper()
	return newCoreWithLimits(t, fake, nil, tune)
}

// newCoreWithLimits builds a core with explicit limits.
func newCoreWithLimits(t *testing.T, fake *fakeServer, limits *clientcore.Limits, tune func(*clientcore.CoreConfig)) (*clientcore.Core, *clientcore.ServerCore) {
	t.Helper()
	core, server := newCoreAttach(t, fake, limits, tune, testServer)
	return core, server
}

// newCoreAttach attaches a server under a chosen key.
func newCoreAttach(t *testing.T, fake *fakeServer, limits *clientcore.Limits, tune func(*clientcore.CoreConfig), serverID string) (*clientcore.Core, *clientcore.ServerCore) {
	t.Helper()
	coreCfg := clientcore.CoreConfig{}
	if limits != nil {
		coreCfg.Limits = *limits
	}
	if tune != nil {
		tune(&coreCfg)
	}
	core := clientcore.NewCore(coreCfg)
	t.Cleanup(func() { _ = core.Close() })
	server, err := core.Attach(serverID, clientkit.ConnectionConfig{
		Endpoint:    "http://artemis.invalid",
		Pin:         testPin,
		Tokens:      clientkit.StaticToken("test-token"),
		Transport:   clientkit.NewHandlerTransport(fake),
		BackoffBase: 20 * time.Millisecond,
		BackoffMax:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	return core, server
}

// mustFocusAndConnect focuses sessions and connects, returning once the
// machine is live.
func mustFocusAndConnect(t *testing.T, server *clientcore.ServerCore, focus ...protocol.ID) {
	t.Helper()
	if len(focus) > 0 {
		if err := server.SetFocus(focus); err != nil {
			t.Fatalf("SetFocus: %v", err)
		}
	}
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitState(t, server, clientkit.StateLive)
}

// awaitState waits for the connection to report a state.
func awaitState(t *testing.T, server *clientcore.ServerCore, want clientkit.State) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if server.State() == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("state machine never reached %s; state is %s (err %v)", want, server.State(), server.Err())
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// awaitCore waits until cond holds on the core's own read API.
func awaitCore(t *testing.T, cond func() bool, describe string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("never observed %s", describe)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

var _ = context.Background
