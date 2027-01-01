package mobileui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// Fixture IDs. The shapes the tests cannot name are the protocol's, spelled
// out in the JSON bodies below.
const (
	wireWorkspace   = "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	wireSession     = "ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	wireSession2    = "ses_0192f3a1-7b1c-7d2e-8f3a-123456789abc"
	wireUserMsg     = "msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	wireReplyMsg    = "msg_0192f3a1-7b1c-7d2e-8f3a-123456789abc"
	wireStreamMsg   = "msg_0192f3a2-7b1c-7d2e-8f3a-123456789abc"
	wireFingerprint = "sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
)

// wireEventSeq numbers the transient envelopes so their IDs stay unique.
var wireEventSeq atomic.Int64

// memorySecrets is the tests' in-memory device-token store.
type memorySecrets struct {
	mu     sync.Mutex
	tokens map[string]string
}

func newMemorySecrets() *memorySecrets {
	return &memorySecrets{tokens: map[string]string{}}
}

func (s *memorySecrets) Get(serverID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	token, ok := s.tokens[serverID]
	return token, ok
}

func (s *memorySecrets) Put(serverID, token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens[serverID] = token
	return nil
}

func (s *memorySecrets) Delete(serverID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, serverID)
	return nil
}

// routeAnswer is one scripted response for a method and path.
type routeAnswer struct {
	status int
	body   string
}

// wireServer is the raw-JSON fake: /meta, the workspace and session lists,
// one focused session's sync read and pending lists, the global feed, one
// session log per focused session, the session commands, and the jobs
// routes the composer's activity capsule drives.
type wireServer struct {
	mu          sync.Mutex
	routes      map[string]routeAnswer
	summaries   string
	sync        map[string]string
	permissions map[string]string
	questions   map[string]string
	models      string
	posts       map[string][]string
	gets        map[string]int
	feeds       map[chan string]struct{}
	logs        map[string]map[chan string]struct{}
	// routeFuncs answers a route from a test function, for timing a script
	// cannot: one request held while a later one answers.
	routeFuncs map[string]func(http.ResponseWriter, *http.Request)
}

func newWireServer() *wireServer {
	return &wireServer{
		routes:      map[string]routeAnswer{},
		sync:        map[string]string{},
		permissions: map[string]string{},
		questions:   map[string]string{},
		posts:       map[string][]string{},
		gets:        map[string]int{},
		feeds:       map[chan string]struct{}{},
		logs:        map[string]map[chan string]struct{}{},
		routeFuncs:  map[string]func(http.ResponseWriter, *http.Request){},
	}
}

// setRoute scripts one response for a method and path.
func (f *wireServer) setRoute(method, path string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[method+" "+path] = routeAnswer{status: status, body: body}
}

// setRouteFunc answers a method and path from fn, ahead of the scripted
// answer: a test parks one request and lets the next through, which a
// static body cannot.
func (f *wireServer) setRouteFunc(method, path string, fn func(http.ResponseWriter, *http.Request)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routeFuncs[method+" "+path] = fn
}

// setSummaries scripts the session list.
func (f *wireServer) setSummaries(body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.summaries = body
}

// setSync scripts one session's sync read.
func (f *wireServer) setSync(id, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sync[id] = body
}

// setPermissions scripts one session's pending permission list.
func (f *wireServer) setPermissions(id, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.permissions[id] = body
}

// publish sends one raw envelope to every attached global feed.
func (f *wireServer) publish(envelope string) {
	f.mu.Lock()
	feeds := make([]chan string, 0, len(f.feeds))
	for feed := range f.feeds {
		feeds = append(feeds, feed)
	}
	f.mu.Unlock()
	for _, feed := range feeds {
		feed <- "data: " + envelope + "\n\n"
	}
}

// postHits reports how many POSTs reached a path suffix.
func (f *wireServer) postHits(suffix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.posts[suffix])
}

// lastPost returns the newest POST body for a path suffix.
func (f *wireServer) lastPost(suffix string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	posts := f.posts[suffix]
	if len(posts) == 0 {
		return ""
	}
	return posts[len(posts)-1]
}

// getHits reports how many GETs reached a path.
func (f *wireServer) getHits(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets[path]
}

// deleteHits reports how many DELETEs reached a path.
func (f *wireServer) deleteHits(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets["DELETE "+path]
}

func (f *wireServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	if r.Method == http.MethodGet {
		f.gets[r.URL.Path]++
	} else {
		f.gets[r.Method+" "+r.URL.Path]++
		if data, err := io.ReadAll(r.Body); err == nil {
			f.posts[pathSuffix(r.URL.Path)] = append(f.posts[pathSuffix(r.URL.Path)], string(data))
		}
	}
	route, ok := f.routes[r.Method+" "+r.URL.Path]
	serve, scripted := f.routeFuncs[r.Method+" "+r.URL.Path]
	f.mu.Unlock()
	if scripted {
		serve(w, r)
		return
	}
	if ok {
		w.WriteHeader(route.status)
		_, _ = io.WriteString(w, route.body)
		return
	}
	switch {
	case r.URL.Path == "/meta":
		writeRawJSON(w, http.StatusOK, fmt.Sprintf(
			`{"protocolVersion":"1.0.0","minClientVersion":"0.1.0","eventSchemaVersion":1,`+
				`"capabilities":["worktrees"],"serverVersion":"wire","fingerprint":%q}`,
			wireFingerprint))
	case strings.HasSuffix(r.URL.Path, "/prepare-session") && r.Method == http.MethodPost:
		writeRawJSON(w, http.StatusOK,
			`{"workspace":{"id":"`+wireWorkspace+`","root":"/repo","name":"repo","revision":1,"created":5},"directory":"/repo","additionalDirectories":[]}`)
	case r.URL.Path == "/api/v1/workspaces":
		writeRawJSON(w, http.StatusOK,
			`{"items":[{"id":"`+wireWorkspace+`","root":"/repo","name":"repo","revision":1,"created":5}]}`)
	case r.URL.Path == "/api/v1/sessions" && r.Method == http.MethodGet:
		f.mu.Lock()
		body := f.summaries
		f.mu.Unlock()
		if body == "" {
			body = `{"items":[]}`
		}
		writeRawJSON(w, http.StatusOK, body)
	case r.URL.Path == "/api/v1/sessions" && r.Method == http.MethodPost:
		// CreateSession.
		writeRawJSON(w, http.StatusCreated, `{"id":"`+wireSession2+`","workspaceID":"`+wireWorkspace+`",`+
			`"directory":"/repo","title":"Created","status":"idle","depth":0,"created":9,"updated":9}`)
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/v1/sessions/"):
		// UpdateSession: the draft's model and agent picks land as patches.
		writeRawJSON(w, http.StatusOK, `{"id":"`+wireSession2+`","workspaceID":"`+wireWorkspace+`",`+
			`"directory":"/repo","title":"Picked","status":"idle","depth":0,"created":9,"updated":9}`)
	case r.URL.Path == "/api/v1/events":
		f.stream(w, r, f.feeds)
	case r.URL.Path == "/api/v1/models":
		f.mu.Lock()
		body := f.models
		f.mu.Unlock()
		if body == "" {
			body = `{"models":[]}`
		}
		writeRawJSON(w, http.StatusOK, body)
	case strings.HasSuffix(r.URL.Path, "/prompt"):
		writeRawJSON(w, http.StatusOK, `{"message":{"id":"`+wireUserMsg+`","role":"user","text":"sent",`+
			`"status":"complete","created":5},"inbox":{"id":"`+wireUserMsg+`","messageID":"`+wireUserMsg+`",`+
			`"delivery":"queue","state":"pending","created":5}}`)
	case strings.HasSuffix(r.URL.Path, "/interrupt"):
		writeRawJSON(w, http.StatusAccepted, `{}`)
	case strings.HasSuffix(r.URL.Path, "/sync"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/sessions/"), "/sync")
		f.mu.Lock()
		body, ok := f.sync[id]
		f.mu.Unlock()
		if !ok {
			writeRawJSON(w, http.StatusNotFound,
				`{"error":{"type":"api","code":"session_not_found","message":"no","status":404}}`)
			return
		}
		writeRawJSON(w, http.StatusOK, body)
	case strings.HasSuffix(r.URL.Path, "/permissions"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/sessions/"), "/permissions")
		f.mu.Lock()
		body := f.permissions[id]
		f.mu.Unlock()
		if body == "" {
			body = `{"requests":[]}`
		}
		writeRawJSON(w, http.StatusOK, body)
	case strings.HasSuffix(r.URL.Path, "/questions"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/sessions/"), "/questions")
		f.mu.Lock()
		body := f.questions[id]
		f.mu.Unlock()
		if body == "" {
			body = `{"questions":[]}`
		}
		writeRawJSON(w, http.StatusOK, body)
	case strings.HasSuffix(r.URL.Path, "/log"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/sessions/"), "/log")
		f.holdLog(w, r, id)
	default:
		http.NotFound(w, r)
	}
}

// stream holds an SSE connection open until the request goes away.
func (f *wireServer) stream(w http.ResponseWriter, r *http.Request, sinks map[chan string]struct{}) {
	frames := make(chan string, 16)
	f.mu.Lock()
	sinks[frames] = struct{}{}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(sinks, frames)
		f.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.(http.Flusher).Flush()
	for {
		select {
		case frame := <-frames:
			_, _ = io.WriteString(w, frame)
			w.(http.Flusher).Flush()
		case <-r.Context().Done():
			return
		}
	}
}

// holdLog ends one session log's replay with the watermark and holds the
// stream open.
func (f *wireServer) holdLog(w http.ResponseWriter, r *http.Request, id string) {
	frames := make(chan string, 16)
	f.mu.Lock()
	if f.logs[id] == nil {
		f.logs[id] = map[chan string]struct{}{}
	}
	f.logs[id][frames] = struct{}{}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.logs[id], frames)
		f.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	writeFrame(w, "data: "+fmt.Sprintf(
		`{"id":"`+wireUserMsg+`","created":1,"type":"log.synced","data":{"watermark":100},"sessionID":%q}`+"\n\n", id))
	for {
		select {
		case frame := <-frames:
			_, _ = io.WriteString(w, frame)
			w.(http.Flusher).Flush()
		case <-r.Context().Done():
			return
		}
	}
}

// writeFrame writes one SSE frame.
func writeFrame(w http.ResponseWriter, frame string) {
	_, _ = io.WriteString(w, frame)
	w.(http.Flusher).Flush()
}

// writeRawJSON answers with a raw JSON body.
func writeRawJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// pathSuffix is a POST path's matching key.
func pathSuffix(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i:]
	}
	return path
}

// wireEnvelope builds one durable event envelope for the global feed.
func wireEnvelope(eventType, session, data string) string {
	return fmt.Sprintf(`{"id":"`+wireUserMsg+`","created":11,"type":%q,"data":%s,"sessionID":%q,`+
		`"durable":{"aggregateID":%q,"seq":11,"version":1}}`,
		eventType, data, session, session)
}

// wireTransientEnvelope builds one transient event envelope for the global
// feed: the shape the real server's memory-only asks and replies ride, with
// no durable block.
func wireTransientEnvelope(eventType, session, data string) string {
	return fmt.Sprintf(`{"id":"evt_wire_%d","created":11,"type":%q,"data":%s,"sessionID":%q}`,
		wireEventSeq.Add(1), eventType, data, session)
}

// wireSessionSync is the fixture session's sync read: a finished prompt, a
// finished reply, a streaming reply, and a busy execution.
func wireSessionSync() string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"busy","agentID":"build","model":"openai/gpt-test","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"` + wireUserMsg + `","role":"user","text":"fix the failing test","status":"complete","created":5},
	    {"id":"` + wireReplyMsg + `","role":"assistant","text":"done: fixed","status":"complete","created":6},
	    {"id":"` + wireStreamMsg + `","role":"assistant","text":"","status":"streaming","created":7}
	  ],
	  "inbox": [],
	  "execution": {"id":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc","status":"running","started":5},
	  "streaming": {"messageID":"` + wireStreamMsg + `","text":"streaming half a reply"},
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`
}

// wireSummaries is the session list: two sessions in the fixture workspace,
// one busy parent and one child.
func wireSummaries() string {
	return `{"items":[
	  {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	   "title":"Wire test","status":"busy","depth":0,"created":5,"updated":900},
	  {"id":"` + wireSession2 + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	   "title":"Child run","status":"idle","parentID":"` + wireSession + `","depth":1,"created":6,"updated":800}
	]}`
}

// wirePermission is the fixture's pending permission request.
func wirePermission() string {
	return `{"requests":[{"id":"per_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"` + wireSession + `",` +
		`"workspaceID":"` + wireWorkspace + `","toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",` +
		`"tool":"bash","action":"bash","resources":[],"required":false,"reason":"rule","createdAt":5}]}`
}

// mobileHarness is one shell over the wire fake, with its own files.
type mobileHarness struct {
	m      *Mobile
	fake   *wireServer
	server *clientcore.ServerCore
	tt     *ui.Tester
	pull   *pullTestDriver
}

// awaitLive waits for one attached server's connection to go live.
func awaitLive(t *testing.T, server *clientcore.ServerCore) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if server.State() == clientkit.StateLive {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the wire server never went live; state %s (err %v)", server.State(), server.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// awaitSession waits for the fixture session's projection to carry its
// messages.
func awaitSession(t *testing.T, server *clientcore.ServerCore) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if proj, ok := server.Session(wireSession); ok && len(proj.Messages) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the projection never carried the fixture session")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// newMobileHarness builds a phone shell over the wire fake: one attached
// server, live, with the fixture session focused and open.
func newMobileHarness(t *testing.T) *mobileHarness {
	return newMobileHarnessSync(t, wireSessionSync(), "")
}

// newMobileHarnessSync builds the shell with a scripted sync read and
// pending-permission fixture.
func newMobileHarnessSync(t *testing.T, sync, permissions string) *mobileHarness {
	t.Helper()
	return newMobileHarnessConfig(t, sync, permissions, MobileConfig{})
}

// newMobileHarnessConfig builds the harness with optional shell injections.
func newMobileHarnessConfig(t *testing.T, sync, permissions string, cfg MobileConfig) *mobileHarness {
	t.Helper()
	fake := newWireServer()
	fake.setSync(wireSession, sync)
	fake.setSummaries(wireSummaries())
	if permissions != "" {
		fake.setPermissions(wireSession, permissions)
	}
	return newMobileHarnessWithFake(t, fake, cfg)
}

// newMobileHarnessWithFake builds the shell over a scripted fake server.
func newMobileHarnessWithFake(t *testing.T, fake *wireServer, cfg MobileConfig) *mobileHarness {
	t.Helper()
	h := &mobileHarness{fake: fake}
	if cfg.RegistryPath == "" {
		cfg.RegistryPath = t.TempDir() + "/registry.json"
	}
	if cfg.SaveStatePath == "" {
		cfg.SaveStatePath = t.TempDir() + "/savestate.json"
	}
	if cfg.Secrets == nil {
		cfg.Secrets = newMemorySecrets()
	}
	m, err := NewMobile(cfg)
	if err != nil {
		t.Fatalf("NewMobile: %v", err)
	}
	h.m = m
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	server, err := m.core.Attach("wire", clientkit.ConnectionConfig{
		Endpoint:  "http://artemis.invalid",
		Pin:       [32]byte{0x02},
		Tokens:    clientkit.StaticToken("test-token"),
		Transport: clientkit.NewHandlerTransport(fake),
		// The fake server's minimum-client floor is test-local; the test
		// builds carry no release version.
		ClientVersion: "0.1.0",
	})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	h.server = server
	m.setServerName("wire", "Build box")
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitLive(t, server)
	m.selectServer("wire")
	m.selectSession(wireWorkspace, wireSession)
	awaitSession(t, server)
	h.pull = installTestPullBinder(m)
	h.tt = ui.NewTester(m.view, 390, 844)
	t.Cleanup(func() {
		m.Close()
	})
	return h
}

// openWorkspacesPage pushes the shell back to the workspace list, the way a
// user backing out of a session lands there.
func (h *mobileHarness) openWorkspacesPage() {
	h.m.popToWorkspaces()
	h.tt.Advance(300 * time.Millisecond)
	h.tt.Frame()
}

// readSaveState reads the save state file's bytes.
func readSaveState(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read save state: %v", err)
	}
	return string(data)
}

// decodeSaveState parses the saved navigation's fields the tests assert on.
type savedNavigation struct {
	Server    string `json:"server"`
	Workspace string `json:"workspace"`
	Session   string `json:"session"`
	Tab       string `json:"tab"`
}

func decodeSaveState(t *testing.T, raw string) savedNavigation {
	t.Helper()
	var file struct {
		Version int             `json:"version"`
		State   savedNavigation `json:"state"`
	}
	if err := json.Unmarshal([]byte(raw), &file); err != nil {
		t.Fatalf("decode save state: %v", err)
	}
	return file.State
}
