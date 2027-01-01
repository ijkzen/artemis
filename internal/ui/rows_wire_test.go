package ui

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The projection-to-rows conversion runs against the real client core: a
// raw-JSON fake server (no protocol imports here) feeds one focused session,
// and the rows come back through clientcore's own read API.
//
// Fixture IDs. The shapes the tests cannot name are the protocol's, spelled
// out in the JSON bodies below.
const (
	wireWorkspace = "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	wireSession   = "ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	wireUserMsg   = "msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	wireReplyMsg  = "msg_0192f3a1-7b1c-7d2e-8f3a-123456789abc"
	wireStreamMsg = "msg_0192f3a2-7b1c-7d2e-8f3a-123456789abc"
)

// wireServer is the raw-JSON fake: a sync read, the pending permission and
// question lists, the global feed, and one session log per focused session.
type wireServer struct {
	mu          sync.Mutex
	sync        map[string]string
	permissions map[string]string
	questions   map[string]string
	replies     map[string]string
	files       map[string]string
	filesFail   map[string]bool
	contents    map[string]string
	ptys        map[string]string
	ptyReplay   string
	// ptyReplays overrides one PTY's replay by ID, and
	// ptyNextCreateReplay is the replay the next created PTY gets;
	// ptyTickets maps an attach token to the PTY it was minted for.
	ptyReplays          map[string]string
	ptyNextCreateReplay string
	ptyTickets          map[string]string
	ptyCloses           bool
	live                chan string
	ptyAttaches         int
	ptyInput            []string
	// ptyConn is the live attach socket, closed on demand to simulate an
	// exited process; ptyCreates counts CreatePTY posts and ptyCreateIDs
	// are the IDs they returned, in order.
	ptyConn      net.Conn
	ptyCreates   int
	ptyCreateIDs []string
	ptyDeleted   []string
	summaries    string
	logs         map[string]map[chan string]struct{}
	feeds        map[chan string]struct{}
	posts        map[string][]string
	gets         map[string]int
	deletes      map[string]int
	// requests records every request's "METHOD /path" in arrival order.
	requests []string
	models   string
	// modelsWorkspaces scripts the catalog a workspaceID query serves: the
	// server merges the project's config over the global one.
	modelsWorkspaces map[string]string
	commands         map[string]string
	skills           map[string]string
	failCommands     bool
	failModels       bool
	meta             string
	pairClaim        string
	pairClaims       int
	routes           map[string]routeAnswer
	// routeFuncs answers a route from a test function, for timing a script
	// cannot: one request held while a later one answers.
	routeFuncs map[string]func(http.ResponseWriter, *http.Request)
	// holds parks a scripted route's answer until its gate is released, so a
	// test controls when the shell sees the response.
	holds map[string]chan *routeAnswer
}

// routeAnswer is one scripted response for a method and path.
type routeAnswer struct {
	status int
	body   string
}

func newWireServer() *wireServer {
	return &wireServer{
		sync:        map[string]string{},
		permissions: map[string]string{},
		questions:   map[string]string{},
		replies:     map[string]string{},
		files:       map[string]string{},
		filesFail:   map[string]bool{},
		contents:    map[string]string{},
		ptys:        map[string]string{},
		ptyReplays:  map[string]string{},
		ptyTickets:  map[string]string{},
		live:        make(chan string, 8),
		logs:        map[string]map[chan string]struct{}{},
		feeds:       map[chan string]struct{}{},
		posts:       map[string][]string{},
		gets:        map[string]int{},
		deletes:     map[string]int{},
		commands:    map[string]string{},
		skills:      map[string]string{},
	}
}

// setFiles scripts one directory listing by the path parameter, "" the root.
func (f *wireServer) setFiles(pathParam, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[pathParam] = body
}

// setFilesPage scripts one page of a directory listing by its path and the
// cursor that follows, "" the first page.
func (f *wireServer) setFilesPage(pathParam, cursor, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[pathParam+"\x00"+cursor] = body
}

// setFilesFail makes one listing page answer 500, for the recovery tests.
func (f *wireServer) setFilesFail(pathParam, cursor string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.filesFail[pathParam+"\x00"+cursor] = true
}

// setFileContent scripts one page of a file's content by its path and the
// cursor that follows, "" the first page.
func (f *wireServer) setFileContent(pathParam, cursor, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.contents[pathParam+"\x00"+cursor] = body
}

// setPTYs scripts one workspace's PTY list.
func (f *wireServer) setPTYs(body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ptys[wireWorkspace] = body
}

// setNextCreateReplay scripts the replay the next created PTY serves, so a
// test can tell two tabs apart.
func (f *wireServer) setNextCreateReplay(replay string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ptyNextCreateReplay = replay
}

// setPTYReplay scripts the replay the attach socket sends, and whether it
// closes with 1000 right after.
func (f *wireServer) setPTYReplay(replay string, closes bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ptyReplay = replay
	f.ptyCloses = closes
}

// pushLive sends one live output frame through the attached socket.
func (f *wireServer) pushLive(frame string) {
	f.mu.Lock()
	live := f.live
	f.mu.Unlock()
	live <- frame
}

// ptyAttachCount reports how many attach tickets were redeemed.
func (f *wireServer) ptyAttachCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ptyAttaches
}

// ptyInputs returns the input frames the attached socket received.
func (f *wireServer) ptyInputs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ptyInput...)
}

// ptyCreateCount reports how many CreatePTY posts arrived.
func (f *wireServer) ptyCreateCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ptyCreates
}

// ptyDeletes returns the PTY IDs the client deleted, in order.
func (f *wireServer) ptyDeletes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ptyDeleted...)
}

// closePTY ends the live attach socket, as an exited process does.
func (f *wireServer) closePTY() {
	f.mu.Lock()
	conn := f.ptyConn
	f.ptyConn = nil
	f.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// setSync scripts one session's sync read.
func (f *wireServer) setSync(id, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sync[id] = body
}

// setSummaries scripts the session list the sidebar reads.
func (f *wireServer) setSummaries(body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.summaries = body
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
		feed <- sseFrame(envelope)
	}
}

// setModels scripts the model catalog the picker reads.
func (f *wireServer) setModels(body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.models = body
}

// setModelsForWorkspace scripts the catalog a workspaceID query serves, the
// merged listing the server produces for a project's own providers.
func (f *wireServer) setModelsForWorkspace(workspace, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.modelsWorkspaces == nil {
		f.modelsWorkspaces = map[string]string{}
	}
	f.modelsWorkspaces[workspace] = body
}

// setCommands scripts one workspace's command list the slash menu reads.
func (f *wireServer) setCommands(workspace, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands[workspace] = body
}

// setSkills scripts one workspace's skill list the slash panel reads.
func (f *wireServer) setSkills(workspace, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.skills[workspace] = body
}

// setRoute scripts one response for a method and path.
func (f *wireServer) setRoute(method, path string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.routes == nil {
		f.routes = map[string]routeAnswer{}
	}
	f.routes[method+" "+path] = routeAnswer{status: status, body: body}
}

// holdRoute parks the route's requests until the returned release scripts
// the answer and lets it through. A request still parked when its connection
// ends is dropped with it, so the harness's close cleans up.
func (f *wireServer) holdRoute(method, path string) (release func(status int, body string)) {
	f.mu.Lock()
	if f.holds == nil {
		f.holds = map[string]chan *routeAnswer{}
	}
	gate := make(chan *routeAnswer, 1)
	f.holds[method+" "+path] = gate
	f.mu.Unlock()
	var once sync.Once
	return func(status int, body string) {
		once.Do(func() {
			f.mu.Lock()
			delete(f.holds, method+" "+path)
			f.mu.Unlock()
			gate <- &routeAnswer{status: status, body: body}
			close(gate)
		})
	}
}

// setRouteFunc answers a method and path from fn, ahead of the scripted
// answer: a test parks one request and lets the next through, which a
// static body or a held route — one gate for every request — cannot.
func (f *wireServer) setRouteFunc(method, path string, fn func(http.ResponseWriter, *http.Request)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.routeFuncs == nil {
		f.routeFuncs = map[string]func(http.ResponseWriter, *http.Request){}
	}
	f.routeFuncs[method+" "+path] = fn
}

// setMeta scripts the /meta response, for the pairing probe.
func (f *wireServer) setMeta(body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.meta = body
}

// setPairClaim scripts the pairing claim's response.
func (f *wireServer) setPairClaim(body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pairClaim = body
}

// pairClaimCount reports how many claims reached the endpoint.
func (f *wireServer) pairClaimCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pairClaims
}

// deleteHits reports how many DELETEs reached a path suffix.
func (f *wireServer) deleteHits(suffix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deletes[suffix]
}

// getHits reports how many GETs reached a path.
func (f *wireServer) getHits(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets[path]
}

// setPermissions scripts one session's pending permission list.
func (f *wireServer) setPermissions(id, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.permissions[id] = body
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

// postBodies copies every POST body for a path suffix, oldest first.
func (f *wireServer) postBodies(suffix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.posts[suffix]...)
}

// requestOrder is one request's arrival index, -1 when it never happened.
func (f *wireServer) requestOrder(methodPath string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, request := range f.requests {
		if request == methodPath {
			return i
		}
	}
	return -1
}

func (f *wireServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var bodyData []byte
	if r.Method != http.MethodGet {
		bodyData, _ = io.ReadAll(r.Body)
	}
	f.mu.Lock()
	// Publish request list, POST bodies and hit counters in one lock critical
	// section: previously f.requests was appended before io.ReadAll and f.posts
	// in a second lock block, so an awaiter seeing the request count increment
	// could immediately read postBodies() and miss the body.
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	if r.Method == http.MethodGet {
		f.gets[r.URL.Path]++
	} else {
		f.posts[pathSuffixOf(r.URL.Path)] = append(f.posts[pathSuffixOf(r.URL.Path)], string(bodyData))
		if r.Method == http.MethodDelete {
			f.deletes[pathSuffixOf(r.URL.Path)]++
		}
	}
	failCommands := f.failCommands
	failModels := f.failModels
	f.mu.Unlock()
	f.mu.Lock()
	serve, scripted := f.routeFuncs[r.Method+" "+r.URL.Path]
	if scripted {
		f.mu.Unlock()
		serve(w, r)
		return
	}
	answer, routed := f.routes[r.Method+" "+r.URL.Path]
	gate := f.holds[r.Method+" "+r.URL.Path]
	f.mu.Unlock()
	if gate != nil {
		select {
		case held := <-gate:
			if held != nil {
				writeRawJSON(w, held.status, held.body)
			}
		case <-r.Context().Done():
		}
		return
	}
	if routed {
		writeRawJSON(w, answer.status, answer.body)
		return
	}
	switch {
	case r.URL.Path == "/meta":
		f.mu.Lock()
		meta := f.meta
		f.mu.Unlock()
		if meta != "" {
			writeRawJSON(w, http.StatusOK, meta)
			return
		}
		writeRawJSON(w, http.StatusOK, fmt.Sprintf(
			`{"protocolVersion":%q,"minClientVersion":%q,"eventSchemaVersion":1,`+
				`"capabilities":["worktrees"],"serverVersion":"wire","fingerprint":%q}`,
			"1.0.0", "0.1.0",
			"sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"))
	case r.URL.Path == "/api/v1/pair/claim" && r.Method == http.MethodPost:
		data, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.posts[pathSuffixOf(r.URL.Path)] = append(f.posts[pathSuffixOf(r.URL.Path)], string(data))
		f.pairClaims++
		claim := f.pairClaim
		f.mu.Unlock()
		if claim == "" {
			writeRawJSON(w, http.StatusOK, `{"device":{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc","name":"desktop","createdAt":1},
				"token":"dev_token_pair","server":{"endpoint":"https://artemis.example.test","protocolVersion":"1.0.0",
				"serverVersion":"1","fingerprint":"sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"},
				"link":{"kind":"direct","endpoint":"https://artemis.example.test"}}`)
			return
		}
		writeRawJSON(w, http.StatusOK, claim)
		writeRawJSON(w, http.StatusOK, fmt.Sprintf(
			`{"protocolVersion":%q,"minClientVersion":%q,"eventSchemaVersion":1,`+
				`"capabilities":["worktrees"],"serverVersion":"wire","fingerprint":%q}`,
			"1.0.0", "0.1.0",
			"sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"))
	case r.URL.Path == "/api/v1/workspaces":
		writeRawJSON(w, http.StatusOK, `{"items":[{"id":"`+wireWorkspace+`","root":"/repo","name":"repo","revision":1,"created":5}]}`)
	case strings.HasSuffix(r.URL.Path, "/prepare-session") && r.Method == http.MethodPost:
		writeRawJSON(w, http.StatusOK, `{"workspace":{"id":"`+wireWorkspace+`","root":"/repo","roots":[{"root":"/repo","isPrimary":true}],"name":"repo","revision":1,"created":5},"directory":"/repo","additionalDirectories":[]}`)
	case r.URL.Path == "/api/v1/sessions" && r.Method == http.MethodGet:
		f.mu.Lock()
		body := f.summaries
		f.mu.Unlock()
		if body == "" {
			body = `{"items":[]}`
		}
		writeRawJSON(w, http.StatusOK, body)
	case r.URL.Path == "/api/v1/sessions":
		// CreateSession.
		writeRawJSON(w, http.StatusCreated, `{"id":"`+wireSession+`","workspaceID":"`+wireWorkspace+`","directory":"/repo","title":"Created","status":"idle","created":5,"updated":5}`)
	case r.URL.Path == "/api/v1/events":
		f.stream(w, r, f.feeds)
	case r.URL.Path == "/api/v1/models":
		f.mu.Lock()
		body := f.models
		ws := r.URL.Query().Get("workspaceID")
		if ws != "" && f.modelsWorkspaces != nil {
			if wsBody := f.modelsWorkspaces[ws]; wsBody != "" {
				body = wsBody
			}
		}
		f.mu.Unlock()
		if failModels {
			writeRawJSON(w, http.StatusInternalServerError, `{"error":{"type":"api","code":"internal","message":"no","status":500}}`)
			return
		}
		if body == "" {
			body = `{"models":[]}`
		}
		writeRawJSON(w, http.StatusOK, body)
	case r.URL.Path == "/api/v1/attachments":
		// UploadAttachment: the stored attachment's metadata. The multipart
		// body itself is the connection's own test.
		writeRawJSON(w, http.StatusCreated,
			`{"id":"att_0192f3a0-7b1c-7d2e-8f3a-123456789abc","filename":"notes.md","mime":"text/markdown","size":5,"sha256":"aa","kind":"text"}`)
	case r.URL.Path == "/api/v1/workspaces/"+wireWorkspace+"/commands":
		f.mu.Lock()
		body := f.commands[wireWorkspace]
		fail := failCommands
		f.mu.Unlock()
		if fail {
			writeRawJSON(w, http.StatusInternalServerError, `{"error":{"type":"api","code":"internal","message":"no","status":500}}`)
			return
		}
		if body == "" {
			body = `{"items":[]}`
		}
		writeRawJSON(w, http.StatusOK, body)
	case r.URL.Path == "/api/v1/workspaces/"+wireWorkspace+"/skills":
		f.mu.Lock()
		body := f.skills[wireWorkspace]
		f.mu.Unlock()
		if body == "" {
			body = `{"items":[]}`
		}
		writeRawJSON(w, http.StatusOK, body)
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/v1/sessions/"):
		// UpdateSession.
		writeRawJSON(w, http.StatusOK, `{"id":"`+wireSession+`","workspaceID":"`+wireWorkspace+`","directory":"/repo","title":"Picked","status":"idle","created":5,"updated":9}`)
	case strings.HasSuffix(r.URL.Path, "/prompt"):
		writeRawJSON(w, http.StatusOK, `{"message":{"id":"`+wireUserMsg+`","role":"user","text":"sent","status":"complete","created":5},`+
			`"inbox":{"id":"`+wireUserMsg+`","messageID":"`+wireUserMsg+`","delivery":"queue","state":"pending","created":5}}`)
	case strings.HasSuffix(r.URL.Path, "/interrupt"):
		writeRawJSON(w, http.StatusAccepted, `{}`)
	case strings.HasSuffix(r.URL.Path, "/sync"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/sessions/"), "/sync")
		f.mu.Lock()
		body, ok := f.sync[id]
		f.mu.Unlock()
		if !ok {
			writeRawJSON(w, http.StatusNotFound, `{"error":{"type":"api","code":"session_not_found","message":"no","status":404}}`)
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
	case strings.HasSuffix(r.URL.Path, "/reply"):
		// A permission or question reply: scripted by full path, else an
		// applied reply naming the ask the path carried.
		f.mu.Lock()
		body, ok := f.replies[r.URL.Path]
		f.mu.Unlock()
		if !ok {
			body = replyBody(r.URL.Path)
		}
		writeRawJSON(w, http.StatusOK, body)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/ptys"):
		// CreatePTY: a fresh PTY per post, as the server starts one.
		f.mu.Lock()
		f.ptyCreates++
		id := fmt.Sprintf("pty_0192f3a0-7b1c-7d2e-8f3a-%012d", f.ptyCreates)
		f.ptyCreateIDs = append(f.ptyCreateIDs, id)
		if f.ptyNextCreateReplay != "" {
			f.ptyReplays[id] = f.ptyNextCreateReplay
			f.ptyNextCreateReplay = ""
		}
		f.mu.Unlock()
		writeRawJSON(w, http.StatusCreated, fmt.Sprintf(
			`{"id":%q,"workspaceID":%q,`+
				`"title":"zsh","shell":"/bin/zsh","workdir":"/repo","status":"running",`+
				`"cols":80,"rows":24,"created":5}`, id, wireWorkspace))
	case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/ptys/"):
		f.mu.Lock()
		f.ptyDeleted = append(f.ptyDeleted, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
		f.mu.Unlock()
		writeRawJSON(w, http.StatusNoContent, "")
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/ptys"):
		f.mu.Lock()
		body := f.ptys[wireWorkspace]
		f.mu.Unlock()
		if body == "" {
			body = `{"items":[]}`
		}
		writeRawJSON(w, http.StatusOK, body)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/attach"):
		// AttachPTY: a single-use ticket, remembered for its PTY.
		f.mu.Lock()
		f.ptyAttaches++
		token := fmt.Sprintf("t%d", f.ptyAttaches)
		trimmed := strings.TrimSuffix(r.URL.Path, "/attach")
		f.ptyTickets[token] = trimmed[strings.LastIndex(trimmed, "/")+1:]
		f.mu.Unlock()
		writeRawJSON(w, http.StatusOK, fmt.Sprintf(
			`{"token":%q,"expiresAt":60000,"wsPath":"/api/v1/ptys/attach?token=%s"}`, token, token))
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/resize"):
		writeRawJSON(w, http.StatusNoContent, "")
	case r.URL.Path == "/api/v1/ptys/attach":
		f.servePTYAttach(w, r)
	case strings.HasSuffix(r.URL.Path, "/files/content"):
		query := r.URL.Query()
		f.mu.Lock()
		body, ok := f.contents[query.Get("path")+"\x00"+query.Get("cursor")]
		f.mu.Unlock()
		if !ok {
			writeRawJSON(w, http.StatusOK, `{"path":"`+query.Get("path")+`","size":0,"text":""}`)
			return
		}
		writeRawJSON(w, http.StatusOK, body)
	case strings.HasSuffix(r.URL.Path, "/files"):
		query := r.URL.Query()
		f.mu.Lock()
		if f.filesFail[query.Get("path")+"\x00"+query.Get("cursor")] {
			f.mu.Unlock()
			writeRawJSON(w, http.StatusInternalServerError, `{"error":{"type":"api","code":"internal","message":"no","status":500}}`)
			return
		}
		body, ok := f.files[query.Get("path")+"\x00"+query.Get("cursor")]
		if !ok {
			body, ok = f.files[query.Get("path")]
		}
		f.mu.Unlock()

		if !ok {
			writeRawJSON(w, http.StatusOK, `{"items":[]}`)
			return
		}
		writeRawJSON(w, http.StatusOK, body)
	case strings.HasSuffix(r.URL.Path, "/log"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/sessions/"), "/log")
		f.mu.Lock()
		if f.logs[id] == nil {
			f.logs[id] = map[chan string]struct{}{}
		}
		logs := f.logs[id]
		f.mu.Unlock()
		// The replay is empty and one log.synced names the watermark; then
		// the log follows live.
		frames := make(chan string, 16)
		logs[frames] = struct{}{}
		defer func() {
			f.mu.Lock()
			delete(logs, frames)
			f.mu.Unlock()
		}()
		w.Header().Set("Content-Type", "text/event-stream")
		writeFrame(w, sseFrame(wireLogSynced(id, 100)))
		for frame := range frames {
			writeFrame(w, frame)
		}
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
			writeFrame(w, frame)
		case <-r.Context().Done():
			return
		}
	}
}

func writeRawJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprint(w, body)
}

func writeFrame(w http.ResponseWriter, frame string) {
	_, _ = fmt.Fprint(w, frame)
	w.(http.Flusher).Flush()
}

// pathSuffixOf is a POST path's matching key.
func pathSuffixOf(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i:]
	}
	return path
}

// replyBody builds the applied reply for one reply path: a permission
// reply for a permission ask, a question reply for a question ask. The
// generated reply types decode strictly, so the shape is complete.
func replyBody(path string) string {
	parts := strings.Split(path, "/")
	if len(parts) >= 7 {
		session, kind, ask := parts[4], parts[5], parts[6]
		if kind == "questions" {
			return fmt.Sprintf(`{"questionID":%q,"sessionID":%q,"answers":[],"dismissed":false,"actor":"local","at":11}`, ask, session)
		}
		return fmt.Sprintf(`{"requestID":%q,"sessionID":%q,"decision":"once","actor":"local","at":11}`, ask, session)
	}
	return `{"actor":"local","at":11}`
}

// sseFrame encodes one envelope as a data line. The envelope is raw JSON so
// the test never imports the protocol package.
func sseFrame(envelope string) string {
	return "data: " + envelope + "\n\n"
}

// wireEventSeq gives every fixture event a fresh ID, as the server does for
// each event it publishes.
var wireEventSeq atomic.Uint64

func wireEventID() string {
	return fmt.Sprintf("evt_wire_%d", wireEventSeq.Add(1))
}

// wireEnvelope builds one event envelope for the feed, transient (no
// durable meta) so the core reduces it as it comes.
func wireEnvelope(eventType, session, data string) string {
	return fmt.Sprintf(`{"id":%q,"created":11,`+
		`"type":%q,"data":%s,"sessionID":%q}`, wireEventID(), eventType, data, session)
}

// wireLogSynced is the log.synced control event a replay ends with.
func wireLogSynced(session string, watermark int64) string {
	return fmt.Sprintf(`{"id":%q,"created":1,`+
		`"type":"log.synced","data":{"watermark":%d},"sessionID":%q}`, wireEventID(), watermark, session)
}

// newWireCore attaches one server to a fresh core over the wire server and
// focuses the fixture session.
func newWireCore(t *testing.T, fake *wireServer) (*clientcore.Core, *clientcore.ServerCore) {
	t.Helper()
	core := clientcore.NewCore(clientcore.CoreConfig{})
	t.Cleanup(func() { _ = core.Close() })
	server, err := core.Attach("wire", clientkit.ConnectionConfig{
		Endpoint:    "http://artemis.invalid",
		Pin:         [32]byte{0x02},
		Tokens:      clientkit.StaticToken("test-token"),
		Transport:   clientkit.NewHandlerTransport(fake),
		BackoffBase: 20 * time.Millisecond,
		BackoffMax:  100 * time.Millisecond,
		// The fake server's minimum-client floor is test-local; the test
		// builds carry no release version.
		ClientVersion: "0.1.0",
	})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if err := server.SetFocus(clientcore.IDs(wireSession)); err != nil {
		t.Fatalf("SetFocus: %v", err)
	}
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if server.State() == clientkit.StateLive {
			return core, server
		}
		if time.Now().After(deadline) {
			t.Fatalf("the wire core never went live; state %s (err %v)", server.State(), server.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// wireSessionSync is the fixture session's sync read: a user prompt, a
// finished reply, a reply still streaming, and a pending inbox item.
func wireSessionSync() string {
	body := map[string]any{}
	raw := `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"busy","agentID":"build","model":"openai/gpt-test","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"` + wireUserMsg + `","role":"user","text":"fix the failing test","status":"complete","created":5},
	    {"id":"` + wireReplyMsg + `","role":"assistant","text":"done: fixed","status":"complete","created":6},
	    {"id":"` + wireStreamMsg + `","role":"assistant","text":"","status":"streaming","created":7}
	  ],
	  "inbox": [
	    {"id":"` + wireSession + `","messageID":"` + wireUserMsg + `","delivery":"queue","state":"pending","created":5}
	  ],
	  "streaming": {"messageID":"` + wireStreamMsg + `","text":"streaming half a reply"},
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		panic(err)
	}
	return raw
}

// wireManyMessagesSync is a sync read whose session carries n finished
// turns, oldest first, each its own text: more history than one page.
func wireManyMessagesSync(n int) string {
	var b strings.Builder
	b.WriteString(`{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"id":"msg_wire_u%03d","role":"user","text":"prompt %03d","status":"complete","created":%d},`, i, i, i*2)
		fmt.Fprintf(&b, `{"id":"msg_wire_%03d","role":"assistant","text":"older reply %03d","status":"complete","created":%d}`, i, i, i*2+1)
	}
	b.WriteString(`],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`)
	return b.String()
}

// wireCardSync is a sync read whose finished reply carries recorded
// reasoning and two tool calls — one succeeded, one failed — so the rows
// conversion meets the wire's content parts.
func wireCardSync() string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"` + wireUserMsg + `","role":"user","text":"inspect the failing test","status":"complete","created":5},
	    {"id":"` + wireReplyMsg + `","role":"assistant","text":"done: inspected","status":"complete","created":6,
	     "reasoning":[{"text":"the failure is in the fixture"}],
	     "toolCalls":[
	       {"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc","tool":"read","title":"Read tracked.txt",
	        "input":{"path":"tracked.txt"},"status":"success",
	        "content":[{"type":"text","text":"original"}],"durationMs":12},
	       {"toolCallID":"call_0192f3a1-7b1c-7d2e-8f3a-123456789abc","tool":"bash",
	        "input":{"command":"false"},"status":"failed",
	        "error":{"type":"exit","message":"exited with code 1"},"durationMs":5}
	     ]}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`
}

// The transcript turns the projection into ZCode's turns: a prompt opens a
// turn, a finished reply stays outside the folded work, and the streaming
// reply's accumulated text is the turn's live text, oldest first.
func TestTranscriptRowsFromProjection(t *testing.T) {
	fake := newWireServer()
	fake.setSync(wireSession, wireSessionSync())
	_, server := newWireCore(t, fake)

	deadline := time.Now().Add(10 * time.Second)
	var proj clientcore.SessionProjection
	for {
		p, ok := server.Session(wireSession)
		if ok && len(p.Messages) == 3 {
			proj = p
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the projection never carried three messages")
		}
		time.Sleep(5 * time.Millisecond)
	}

	entries := clientui.BuildTranscript(&proj)
	if len(entries) != 1 || entries[0].Turn == nil {
		t.Fatalf("entries = %v, want one turn", entryIDs(entries))
	}
	turn := entries[0].Turn
	if turn.ID != wireUserMsg || turn.User == nil || turn.User.Text != "fix the failing test" {
		t.Errorf("user row = %+v", turn.User)
	}
	if turn.Text != nil {
		t.Errorf("running turn lifted text out of work: %+v", turn.Text)
	}
	if len(turn.Work) != 2 || turn.Work[0].Text != "done: fixed" || turn.Work[0].Kind != clientui.TranscriptAssistant ||
		turn.Work[1].Text != "streaming half a reply" || !turn.Work[1].Streaming {
		t.Errorf("work = %+v, want finished text and live text both in Work in row order", turn.Work)
	}
	if !turn.Running || !turn.Loading {
		t.Errorf("the streaming turn is not running")
	}
}

// A message's reasoning, text, and tool calls become the turn's work in part
// order — the prose above the calls it introduced — all keyed by stable IDs.
// Rows after the text keep it inside the work instead of lifting it to the
// reply, so no row the reader is looking at moves when the step moves on.
func TestTranscriptRowsCarryReasoningAndToolCards(t *testing.T) {
	fake := newWireServer()
	fake.setSync(wireSession, wireCardSync())
	_, server := newWireCore(t, fake)

	deadline := time.Now().Add(10 * time.Second)
	var proj clientcore.SessionProjection
	for {
		p, ok := server.Session(wireSession)
		if ok && len(p.Messages) == 2 {
			proj = p
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the projection never carried two messages")
		}
		time.Sleep(5 * time.Millisecond)
	}

	entries := clientui.BuildTranscript(&proj)
	if len(entries) != 1 {
		t.Fatalf("entries = %v, want one turn", entryIDs(entries))
	}
	turn := entries[0].Turn
	if turn.User == nil || turn.User.Text != "inspect the failing test" {
		t.Fatalf("user row = %+v, want the prompt", turn.User)
	}
	if len(turn.Work) != 4 {
		t.Fatalf("work rows = %d (%v), want the reasoning, the text, and both calls", len(turn.Work), turn.Work)
	}
	if turn.Work[0].Kind != clientui.TranscriptReasoning || turn.Work[0].Text != "the failure is in the fixture" {
		t.Errorf("reasoning row = %+v, want the recorded reasoning", turn.Work[0])
	}
	if turn.Work[0].ID != string(wireReplyMsg)+":rsn:0" {
		t.Errorf("reasoning key = %q, want a stable message key", turn.Work[0].ID)
	}
	if turn.Work[1].Kind != clientui.TranscriptAssistant || turn.Work[1].Text != "done: inspected" {
		t.Errorf("text row = %+v, want the message's text above the calls it introduced", turn.Work[1])
	}
	if turn.Text != nil {
		t.Errorf("reply = %+v, want no reply: the text has rows after it", turn.Text)
	}
	card := turn.Work[2].Card
	if card == nil || card.Tool != "read" || card.Path != "tracked.txt" {
		t.Fatalf("card = %+v, want the read call", card)
	}
	if card.Status != "success" || !strings.Contains(card.Output, "original") {
		t.Errorf("card outcome = %+v, want the succeeded call's result", card)
	}
	if !strings.Contains(card.Input, `"path": "tracked.txt"`) {
		t.Errorf("card input = %q, want the pretty input JSON", card.Input)
	}
	if card.DurationMS != 12 {
		t.Errorf("card duration = %d, want 12", card.DurationMS)
	}
	failed := turn.Work[3].Card
	if failed == nil || failed.Status != "failed" || failed.Error != "exited with code 1" {
		t.Errorf("failed card = %+v, want the typed failure", failed)
	}
	if turn.Work[3].ID == turn.Work[2].ID {
		t.Errorf("two calls share the key %q", turn.Work[2].ID)
	}
}

// wireCompactedSync is a sync read whose session carries three finished
// turns with two compaction records between them, so the rows conversion
// has to place each marker at its own boundary: the first marker after the
// summarized-through second message, the second after the fourth.
func wireCompactedSync() string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"msg_wire_000","role":"user","text":"first prompt","status":"complete","created":1},
	    {"id":"msg_wire_001","role":"assistant","text":"first reply","status":"complete","created":2},
	    {"id":"msg_wire_002","role":"user","text":"second prompt","status":"complete","created":3},
	    {"id":"msg_wire_003","role":"assistant","text":"second reply","status":"complete","created":4},
	    {"id":"msg_wire_004","role":"user","text":"third prompt","status":"complete","created":5},
	    {"id":"msg_wire_005","role":"assistant","text":"third reply","status":"complete","created":6}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": [
	    {"id":"cmp_wire_a","agent":"compaction","trigger":"overflow","summary":"One",
	     "firstKeptMessageID":"msg_wire_002","summarizedThroughMessageID":"msg_wire_001",
	     "beforeTokens":100,"afterTokens":10,"created":3},
	    {"id":"cmp_wire_b","agent":"compaction","trigger":"overflow","summary":"Two",
	     "firstKeptMessageID":"msg_wire_004","summarizedThroughMessageID":"msg_wire_003",
	     "beforeTokens":100,"afterTokens":10,"created":5}
	  ]
	}`
}

// wireCompactedTrimmedSync is the same compacted session as the client's
// bound holds it: the summarized messages dropped from the projection, so
// one marker's anchors are both gone and the other's first kept message is
// the oldest message the client still carries.
func wireCompactedTrimmedSync() string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"msg_wire_002","role":"user","text":"second prompt","status":"complete","created":3},
	    {"id":"msg_wire_003","role":"assistant","text":"second reply","status":"complete","created":4},
	    {"id":"msg_wire_004","role":"user","text":"third prompt","status":"complete","created":5},
	    {"id":"msg_wire_005","role":"assistant","text":"third reply","status":"complete","created":6}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": [
	    {"id":"cmp_wire_a","agent":"compaction","trigger":"overflow","summary":"One",
	     "firstKeptMessageID":"msg_wire_001","summarizedThroughMessageID":"msg_wire_000",
	     "beforeTokens":100,"afterTokens":10,"created":2},
	    {"id":"cmp_wire_b","agent":"compaction","trigger":"overflow","summary":"Two",
	     "firstKeptMessageID":"msg_wire_002","summarizedThroughMessageID":"msg_wire_001",
	     "beforeTokens":100,"afterTokens":10,"created":3}
	  ]
	}`
}

// The compaction markers sit where their timestamps place them: in this
// fixture each one ran between two turns, so each renders after the turn it
// summarized and before the first kept one — not in one block at the bottom.
func TestTranscriptRowsPlaceCompactionMarkers(t *testing.T) {
	fake := newWireServer()
	fake.setSync(wireSession, wireCompactedSync())
	_, server := newWireCore(t, fake)

	deadline := time.Now().Add(10 * time.Second)
	var proj clientcore.SessionProjection
	for {
		p, ok := server.Session(wireSession)
		if ok && len(p.Messages) == 6 && len(p.Compactions) == 2 {
			proj = p
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the projection never carried the compacted session")
		}
		time.Sleep(5 * time.Millisecond)
	}

	entries := clientui.BuildTranscript(&proj)
	want := []string{
		"msg_wire_000", "cmp:cmp_wire_a",
		"msg_wire_002", "cmp:cmp_wire_b",
		"msg_wire_004",
	}
	if len(entries) != len(want) {
		t.Fatalf("entries = %d (%v), want %d", len(entries), entryIDs(entries), len(want))
	}
	for i, id := range want {
		if entries[i].ID != id {
			t.Fatalf("entry %d = %q, want %q (all: %v)", i, entries[i].ID, id, entryIDs(entries))
		}
	}
	if entries[1].Notice == nil || entries[1].Notice.Label != "Compaction" {
		t.Errorf("marker entry = %+v, want the compaction marker", entries[1])
	}

	// Past the client's message bound, the summarized messages are gone: a
	// marker whose anchors are both out of the window opens the transcript,
	// and the other sits before the first kept message it still holds.
	fake.setSync(wireSession, wireCompactedTrimmedSync())
	server.Connection().Suspend()
	server.Connection().Resume()
	awaitLive(t, server)
	deadline = time.Now().Add(10 * time.Second)
	for {
		if p, ok := server.Session(wireSession); ok && len(p.Messages) == 4 {
			proj = p
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the trimmed projection never landed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	entries = clientui.BuildTranscript(&proj)
	want = []string{
		"cmp:cmp_wire_a", "cmp:cmp_wire_b",
		"msg_wire_002", "msg_wire_004",
	}
	if len(entries) != len(want) {
		t.Fatalf("trimmed entries = %d (%v), want %d", len(entries), entryIDs(entries), len(want))
	}
	for i, id := range want {
		if entries[i].ID != id {
			t.Fatalf("trimmed entry %d = %q, want %q (all: %v)", i, entries[i].ID, id, entryIDs(entries))
		}
	}
}

// entryIDs is an entry list's IDs, for failure messages.
func entryIDs(entries []clientui.TranscriptEntry) []string {
	ids := make([]string, len(entries))
	for i, entry := range entries {
		ids[i] = entry.ID
	}
	return ids
}

// The session's title and the pending counts the chip shows come from the
// projection.
func TestSessionTitleAndPending(t *testing.T) {
	fake := newWireServer()
	fake.setSync(wireSession, wireSessionSync())
	_, server := newWireCore(t, fake)

	deadline := time.Now().Add(10 * time.Second)
	var proj clientcore.SessionProjection
	for {
		p, ok := server.Session(wireSession)
		if ok && len(p.Messages) == 3 {
			proj = p
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the projection never carried three messages")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := proj.Session.Title; got != "Wire test" {
		t.Errorf("title = %q, want Wire test", got)
	}
	approvals, questions := PendingCount(&proj)
	if approvals != 0 || questions != 0 {
		t.Errorf("pending = %d/%d, want 0/0", approvals, questions)
	}
}

var _ = context.Background

// servePTYAttach upgrades the attach route, replays the scripted ring plus
// one cursor frame, streams pushed live frames, and records the client's
// input frames until a side closes.
func (f *wireServer) servePTYAttach(w http.ResponseWriter, r *http.Request) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unavailable", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	key := r.Header.Get("Sec-WebSocket-Key")
	digest := sha1.Sum([]byte(key + wsGUIDSuffix))
	_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\n"+
		"Upgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(digest[:]))
	_ = rw.Flush()

	out := bufio.NewWriter(conn)
	f.mu.Lock()
	replay := f.ptyReplays[f.ptyTickets[r.URL.Query().Get("token")]]
	if replay == "" {
		replay = f.ptyReplay
	}
	// Only the first attach closes right away, so a reattach keeps its
	// socket open and the drawer shows the restored state.
	closes := f.ptyCloses && f.ptyAttaches <= 1
	if !closes {
		f.ptyConn = conn
	}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		if f.ptyConn == conn {
			f.ptyConn = nil
		}
		f.mu.Unlock()
	}()
	if replay != "" {
		_ = wsWriteFrame(out, 0x1, []byte(replay))
	}
	_ = wsWriteFrame(out, 0x1, []byte{0})
	if closes {
		var payload [2]byte
		binary.BigEndian.PutUint16(payload[:], 1000)
		_ = wsWriteFrame(out, 0x8, payload[:])
		return
	}
	// The relay: client frames in, pushed live frames out, either order.
	reader := bufio.NewReader(conn)
	live := make(chan string)
	f.mu.Lock()
	fakeLive := f.live
	f.mu.Unlock()
	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		for frame := range fakeLive {
			live <- frame
		}
	}()
	go func() {
		<-pumpDone
		// Unblock the socket read when the test's live channel closes.
		_ = conn.Close()
	}()
	clientFrames := make(chan clientFrame, 4)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			opcode, payload, err := wsReadFrame(reader)
			if err != nil {
				return
			}
			clientFrames <- clientFrame{opcode: opcode, payload: payload}
		}
	}()
	for {
		select {
		case frame := <-live:
			if err := wsWriteFrame(out, 0x1, []byte(frame)); err != nil {
				return
			}
		case frame := <-clientFrames:
			switch frame.opcode {
			case 0x8:
				return
			case 0x9:
				_ = wsWriteFrame(out, 0xA, frame.payload)
			case 0x1, 0x2:
				f.mu.Lock()
				f.ptyInput = append(f.ptyInput, string(frame.payload))
				f.mu.Unlock()
			}
		}
	}
}

// clientFrame is one frame the attached client sent.
type clientFrame struct {
	opcode  byte
	payload []byte
}

// wsGUIDSuffix is the RFC 6455 accept-key suffix.
const wsGUIDSuffix = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// wsWriteFrame writes one unmasked server frame.
func wsWriteFrame(w *bufio.Writer, opcode byte, payload []byte) error {
	var header [10]byte
	header[0] = 0x80 | opcode
	n := 2
	switch length := len(payload); {
	case length < 126:
		header[1] = byte(length)
	case length <= 65535:
		header[1] = 126
		binary.BigEndian.PutUint16(header[2:], uint16(length))
		n = 4
	default:
		header[1] = 127
		binary.BigEndian.PutUint64(header[2:], uint64(length))
		n = 10
	}
	if _, err := w.Write(header[:n]); err != nil {
		return err
	}
	if _, err := w.Write(payload); err != nil {
		return err
	}
	return w.Flush()
}

// wsReadFrame reads one masked client frame.
func wsReadFrame(r *bufio.Reader) (byte, []byte, error) {
	var header [2]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	opcode := header[0] & 0x0f
	length := int64(header[1] & 0x7f)
	switch length {
	case 126:
		var extended [2]byte
		if _, err := io.ReadFull(r, extended[:]); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint16(extended[:]))
	case 127:
		var extended [8]byte
		if _, err := io.ReadFull(r, extended[:]); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint64(extended[:]))
	}
	var mask [4]byte
	if _, err := io.ReadFull(r, mask[:]); err != nil {
		return 0, nil, err
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	return opcode, payload, nil
}
