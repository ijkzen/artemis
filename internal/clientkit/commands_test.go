package clientkit_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

const promptMessage = "msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc"

// cmdServer scripts the command endpoints a connection posts to. It records
// every request path and decoded body so tests can assert what crossed the
// wire, and answers from a table of canned statuses and payloads.
type cmdServer struct {
	mu           sync.Mutex
	status       map[string]int
	body         map[string]string
	posts        map[string][]string
	contentTypes map[string][]string
	queries      map[string][]string
	delays       map[string]time.Duration
}

func newCmdServer() *cmdServer {
	return &cmdServer{
		status:       map[string]int{},
		body:         map[string]string{},
		posts:        map[string][]string{},
		contentTypes: map[string][]string{},
		queries:      map[string][]string{},
		delays:       map[string]time.Duration{},
	}
}

// delay makes responses for a path suffix wait before they are written.
func (f *cmdServer) delay(suffix string, d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delays[suffix] = d
}

// answer scripts the status and body for requests whose path ends in suffix.
func (f *cmdServer) answer(suffix string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[suffix] = status
	f.body[suffix] = body
}

// hits reports how many posts reached a path suffix.
func (f *cmdServer) hits(suffix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.posts[suffix])
}

// lastPost returns the body of the newest post to a path suffix.
func (f *cmdServer) lastPost(suffix string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	posts := f.posts[suffix]
	if len(posts) == 0 {
		return ""
	}
	return posts[len(posts)-1]
}

// lastContentType returns the Content-Type header of the newest post to a
// path suffix.
func (f *cmdServer) lastContentType(suffix string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	types := f.contentTypes[suffix]
	if len(types) == 0 {
		return ""
	}
	return types[len(types)-1]
}

func (f *cmdServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/meta" {
		writeJSON(w, http.StatusOK, fakeMeta{
			protocolVersion: protocol.ProtocolVersion,
			fingerprint:     protocol.FormatFingerprint(connPin),
			minClient:       protocol.MinClientVersion,
		})
		return
	}
	data, _ := io.ReadAll(r.Body)
	suffix := pathSuffix(r.URL.Path)
	f.mu.Lock()
	f.posts[suffix] = append(f.posts[suffix], string(data))
	f.contentTypes[suffix] = append(f.contentTypes[suffix], r.Header.Get("Content-Type"))
	f.queries[suffix] = append(f.queries[suffix], r.URL.RawQuery)
	status, ok := f.status[suffix]
	body := f.body[suffix]
	delay := f.delays[suffix]
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	writeRaw(w, status, body)
}

func pathSuffix(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i:]
	}
	return path
}

func writeRaw(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func errorBody(status int, family, code, message string) string {
	return fmt.Sprintf(`{"error":{"type":%q,"code":%q,"message":%q,"status":%d}}`,
		family, code, message, status)
}

func newCmdConn(t *testing.T, fake *cmdServer) *clientkit.Connection {
	t.Helper()
	conn, err := clientkit.NewConnection(clientkit.ConnectionConfig{
		Endpoint:  "http://artemis.invalid",
		Pin:       connPin,
		Tokens:    clientkit.StaticToken("test-token"),
		Transport: clientkit.NewHandlerTransport(fake),
	})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// TestConnectionSendPromptPostsThePromptAndDecodesTheReply proves the prompt
// command posts to the session prompt endpoint with the idempotent inbox ID
// and decodes the message and inbox item it returns.
func TestConnectionSendPromptPostsThePromptAndDecodesTheReply(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/prompt", http.StatusOK,
		`{"message":{"id":"`+promptMessage+`","role":"user","text":"hi","status":"complete","created":5},
		  "inbox":{"id":"`+promptMessage+`","messageID":"`+promptMessage+`","delivery":"queue","state":"pending","created":5}}`)
	conn := newCmdConn(t, fake)

	prompt, err := conn.SendPrompt(context.Background(), protocol.ID(watchSession), &protocol.PromptRequest{
		ID:   protocol.NewOptID(protocol.ID(promptMessage)),
		Text: protocol.NewOptString("hi"),
	})
	if err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	if prompt.Message.ID != protocol.ID(promptMessage) || prompt.Inbox.Delivery != protocol.InboxDeliveryQueue {
		t.Fatalf("prompt = %+v, want the decoded message and inbox item", prompt)
	}
	if got := fake.hits("/prompt"); got != 1 {
		t.Fatalf("prompt posted %d times, want 1", got)
	}
	var sent protocol.PromptRequest
	if err := json.Unmarshal([]byte(fake.lastPost("/prompt")), &sent); err != nil {
		t.Fatalf("decode sent prompt: %v", err)
	}
	if sent.ID.Or("") != promptMessage || sent.Text.Or("") != "hi" {
		t.Errorf("sent prompt = %+v, want the idempotent ID and text", sent)
	}
}

// TestConnectionInterruptPostsAndAcceptsTheAck proves the interrupt command
// posts to the session interrupt endpoint and accepts the 202 with no body.
func TestConnectionInterruptPostsAndAcceptsTheAck(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/interrupt", http.StatusAccepted, "")
	conn := newCmdConn(t, fake)

	if err := conn.Interrupt(context.Background(), protocol.ID(watchSession)); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	if got := fake.hits("/interrupt"); got != 1 {
		t.Fatalf("interrupt posted %d times, want 1", got)
	}
	if body := fake.lastPost("/interrupt"); body != "" {
		t.Errorf("interrupt body = %q, want empty", body)
	}
}

// TestConnectionReplyPermissionPostsTheDecision proves the permission reply
// command posts the decision and decodes the winning reply.
func TestConnectionReplyPermissionPostsTheDecision(t *testing.T) {
	t.Parallel()

	const request = "per_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	fake := newCmdServer()
	fake.answer("/reply", http.StatusOK,
		`{"requestID":"`+request+`","sessionID":"`+watchSession+`","decision":"once","actor":"local","at":7}`)
	conn := newCmdConn(t, fake)

	reply, err := conn.ReplyPermission(context.Background(), protocol.ID(watchSession), protocol.ID(request),
		&protocol.PermissionReplyRequest{Decision: protocol.PermissionDecisionOnce})
	if err != nil {
		t.Fatalf("ReplyPermission: %v", err)
	}
	if reply.RequestID != protocol.ID(request) || reply.Decision != protocol.PermissionDecisionOnce {
		t.Fatalf("reply = %+v, want the decoded decision", reply)
	}
	var sent protocol.PermissionReplyRequest
	if err := json.Unmarshal([]byte(fake.lastPost("/reply")), &sent); err != nil {
		t.Fatalf("decode sent reply: %v", err)
	}
	if sent.Decision != protocol.PermissionDecisionOnce {
		t.Errorf("sent decision = %s, want once", sent.Decision)
	}
}

// TestConnectionReplyQuestionPostsTheAnswers proves the question reply
// command posts the answers and decodes the winning reply.
func TestConnectionReplyQuestionPostsTheAnswers(t *testing.T) {
	t.Parallel()

	const question = "qst_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	fake := newCmdServer()
	fake.answer("/reply", http.StatusOK,
		`{"questionID":"`+question+`","sessionID":"`+watchSession+`","answers":[["a"]],"dismissed":false,"actor":"local","at":7}`)
	conn := newCmdConn(t, fake)

	reply, err := conn.ReplyQuestion(context.Background(), protocol.ID(watchSession), protocol.ID(question),
		&protocol.QuestionReplyRequest{Answers: [][]string{{"a"}}})
	if err != nil {
		t.Fatalf("ReplyQuestion: %v", err)
	}
	if reply.QuestionID != protocol.ID(question) || len(reply.Answers) != 1 || reply.Answers[0][0] != "a" {
		t.Fatalf("reply = %+v, want the decoded answers", reply)
	}
}

// TestConnectionCompactSessionPostsAndDecodesTheCompaction proves the compact
// command posts to the session compact endpoint with no body and decodes the
// stored compaction record.
func TestConnectionCompactSessionPostsAndDecodesTheCompaction(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/compact", http.StatusOK,
		`{"id":"cmp_0192f3a0-7b1c-7d2e-8f3a-123456789abc","agent":"compaction","trigger":"manual",`+
			`"summary":"Objective: test","firstKeptMessageID":"`+promptMessage+`",`+
			`"summarizedThroughMessageID":"`+promptMessage+`","beforeTokens":100,"afterTokens":20,"created":5}`)
	conn := newCmdConn(t, fake)

	record, err := conn.CompactSession(context.Background(), protocol.ID(watchSession))
	if err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	if record.ID != protocol.ID("cmp_0192f3a0-7b1c-7d2e-8f3a-123456789abc") || record.Trigger != protocol.CompactionTriggerManual {
		t.Fatalf("record = %+v, want the decoded manual compaction", record)
	}
	if got := fake.hits("/compact"); got != 1 {
		t.Fatalf("compact posted %d times, want 1", got)
	}
	if body := fake.lastPost("/compact"); body != "" {
		t.Errorf("compact body = %q, want empty", body)
	}
}

// TestConnectionCompactSessionOutlivesTheDefaultRequestTimeout proves manual
// compaction waits on the blocking summary generation instead of being cut at
// the connection's short non-stream timeout.
func TestConnectionCompactSessionOutlivesTheDefaultRequestTimeout(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/compact", http.StatusOK,
		`{"id":"cmp_0192f3a0-7b1c-7d2e-8f3a-123456789abc","agent":"compaction","trigger":"manual",`+
			`"summary":"Objective: slow","firstKeptMessageID":"`+promptMessage+`",`+
			`"summarizedThroughMessageID":"`+promptMessage+`","beforeTokens":100,"afterTokens":20,"created":5}`)
	fake.delay("/compact", 80*time.Millisecond)
	conn, err := clientkit.NewConnection(clientkit.ConnectionConfig{
		Endpoint:       "http://artemis.invalid",
		Pin:            connPin,
		Tokens:         clientkit.StaticToken("test-token"),
		Transport:      clientkit.NewHandlerTransport(fake),
		RequestTimeout: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	record, err := conn.CompactSession(ctx, protocol.ID(watchSession))
	if err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	if record.ID != protocol.ID("cmp_0192f3a0-7b1c-7d2e-8f3a-123456789abc") {
		t.Errorf("record = %+v, want the decoded compaction", record)
	}
}

// TestConnectionReloadConfigPostsTheWorkspaceAndDecodesTheRevision proves the
// reload command posts with the workspace query and decodes the revision.
func TestConnectionReloadConfigPostsTheWorkspaceAndDecodesTheRevision(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/reload", http.StatusOK,
		`{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":"project",`+
			`"workspaceID":"`+watchWorkspace+`","sources":[],"diagnostics":[],"values":{},"updated":7}`)
	conn := newCmdConn(t, fake)

	revision, err := conn.ReloadConfig(context.Background(), protocol.ID(watchWorkspace))
	if err != nil {
		t.Fatalf("ReloadConfig: %v", err)
	}
	if revision.Scope != protocol.ConfigRevisionScopeProject || revision.Revision != "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("revision = %+v, want the decoded project revision", revision)
	}
	if got := fake.hits("/reload"); got != 1 {
		t.Fatalf("reload posted %d times, want 1", got)
	}
	queries := fake.queryHits("/reload")
	if len(queries) != 1 || queries[0] != "workspaceID="+watchWorkspace {
		t.Errorf("reload queries = %v, want workspaceID=%s", queries, watchWorkspace)
	}
}

// TestConnectionReloadConfigWithoutAWorkspaceOmitsTheQuery proves the empty
// workspace case reloads globally with no filter.
func TestConnectionReloadConfigWithoutAWorkspaceOmitsTheQuery(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/reload", http.StatusOK,
		`{"revision":"cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","scope":"global",`+
			`"sources":[],"diagnostics":[],"values":{},"updated":7}`)
	conn := newCmdConn(t, fake)

	if _, err := conn.ReloadConfig(context.Background(), ""); err != nil {
		t.Fatalf("ReloadConfig: %v", err)
	}
	if queries := fake.queryHits("/reload"); len(queries) != 1 || queries[0] != "" {
		t.Errorf("reload queries = %v, want one empty query", queries)
	}
}

// TestConnectionCommandsCarryTheErrorEnvelope proves command failures cross
// the wire as the typed Error envelope.
func TestConnectionCommandsCarryTheErrorEnvelope(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/prompt", http.StatusConflict, errorBody(409, "conflict", "id_conflict", "taken"))
	fake.answer("/reply", http.StatusNotFound, errorBody(404, "not_found", "permission_not_pending", "gone"))
	conn := newCmdConn(t, fake)

	_, err := conn.SendPrompt(context.Background(), protocol.ID(watchSession), &protocol.PromptRequest{
		Text: protocol.NewOptString("hi"),
	})
	var api *clientkit.APIError
	if !errors.As(err, &api) || api.Code != "id_conflict" || api.Status != http.StatusConflict {
		t.Fatalf("SendPrompt error = %v, want the 409 id_conflict APIError", err)
	}

	_, err = conn.ReplyPermission(context.Background(), protocol.ID(watchSession), protocol.ID(promptMessage),
		&protocol.PermissionReplyRequest{Decision: protocol.PermissionDecisionOnce})
	if !errors.As(err, &api) || api.Code != "permission_not_pending" {
		t.Fatalf("ReplyPermission error = %v, want the 404 permission_not_pending APIError", err)
	}
}

// TestEventBufferKeepsTheNewestWithinTheCountBound proves the documented
// global buffer holds the documented 4096 events by default and drops the
// oldest once more arrive.
func TestEventBufferKeepsTheNewestWithinTheCountBound(t *testing.T) {
	t.Parallel()

	buffer := clientkit.NewEventBuffer(clientkit.DefaultFastPathBuffer, clientkit.DefaultFastPathBufferBytes)
	const total = clientkit.DefaultFastPathBuffer + 200
	for seq := range total {
		buffer.Add(renamedEvent(int64(seq)))
	}
	if buffer.Len() != clientkit.DefaultFastPathBuffer {
		t.Fatalf("buffered %d events, want %d", buffer.Len(), clientkit.DefaultFastPathBuffer)
	}
	first, err := seqOf(buffer, 0)
	if err != nil {
		t.Fatalf("first buffered event: %v", err)
	}
	if first != total-clientkit.DefaultFastPathBuffer {
		t.Errorf("first buffered event is seq %d, want %d: the oldest must drop first",
			first, total-clientkit.DefaultFastPathBuffer)
	}
}

// TestEventBufferKeepsTheNewestWithinTheByteBound proves the byte bound cuts
// before the count bound when events are large.
func TestEventBufferKeepsTheNewestWithinTheByteBound(t *testing.T) {
	t.Parallel()

	buffer := clientkit.NewEventBuffer(clientkit.DefaultFastPathBuffer, clientkit.DefaultFastPathBufferBytes)
	const total = clientkit.DefaultFastPathBuffer + 200
	for seq := range total {
		buffer.Add(renamedEvent(int64(seq), strings.Repeat("x", 1200)))
	}
	if buffer.Len() == 0 || buffer.Len() >= clientkit.DefaultFastPathBuffer {
		t.Fatalf("buffered %d events, want the byte bound to cut below the count bound", buffer.Len())
	}
	if buffer.Bytes() > clientkit.DefaultFastPathBufferBytes {
		t.Errorf("buffered %d bytes, want at most %d", buffer.Bytes(), clientkit.DefaultFastPathBufferBytes)
	}
	first, err := seqOf(buffer, 0)
	if err != nil {
		t.Fatalf("first buffered event: %v", err)
	}
	if first <= int64(total-clientkit.DefaultFastPathBuffer) {
		t.Errorf("first buffered event is seq %d, want above %d: the byte bound must cut deeper than the count bound",
			first, total-clientkit.DefaultFastPathBuffer)
	}
	last, err := seqOf(buffer, buffer.Len()-1)
	if err != nil {
		t.Fatalf("last buffered event: %v", err)
	}
	if last != total-1 {
		t.Fatalf("last buffered event seq %d, want %d: the newest must survive", last, total-1)
	}
}

// TestEventBufferHonorsConfiguredBounds proves a connection can carry the
// mobile bounds: a smaller count and byte bound that drop the oldest buffered
// events, including a single event larger than the whole buffer.
func TestEventBufferHonorsConfiguredBounds(t *testing.T) {
	t.Parallel()

	buffer := clientkit.NewEventBuffer(2, envelopeWireSize(renamedEvent(0))+1)
	for seq := range 6 {
		buffer.Add(renamedEvent(int64(seq)))
	}
	if buffer.Len() != 1 {
		t.Fatalf("buffered %d events, want exactly the newest one", buffer.Len())
	}
	if seq, err := seqOf(buffer, 0); err != nil || seq != 5 {
		t.Fatalf("newest buffered event seq %d (%v), want 5", seq, err)
	}

	huge := clientkit.NewEventBuffer(4, 8)
	huge.Add(renamedEvent(1))
	if huge.Len() != 0 {
		t.Fatalf("an event larger than the whole buffer was kept (%d events)", huge.Len())
	}
}

// TestEventBufferReplaysInArrivalOrder proves Each replays the buffered
// events oldest first, which is the order the initial sync must keep.
func TestEventBufferReplaysInArrivalOrder(t *testing.T) {
	t.Parallel()

	buffer := clientkit.NewEventBuffer(10, 0)
	for seq := range 5 {
		buffer.Add(renamedEvent(int64(seq)))
	}
	var seen []int64
	buffer.Each(func(envelope protocol.EventEnvelope) {
		var data protocol.SessionRenamedData
		if err := json.Unmarshal(envelope.Data, &data); err != nil {
			t.Fatalf("decode buffered event: %v", err)
		}
		seq, err := strconv.ParseInt(strings.TrimLeft(data.Title, "x"), 10, 64)
		if err != nil {
			t.Fatalf("buffered title %q: %v", data.Title, err)
		}
		seen = append(seen, seq)
	})
	want := []int64{0, 1, 2, 3, 4}
	if !slices.Equal(seen, want) {
		t.Errorf("replayed %v, want %v", seen, want)
	}
	if buffer.Bytes() == 0 {
		t.Error("Bytes() reported zero for a non-empty buffer")
	}
	buffer.Reset()
	if buffer.Len() != 0 || buffer.Bytes() != 0 {
		t.Error("Reset did not empty the buffer")
	}
}

// renamedEvent builds a durable session.renamed envelope whose title names
// seq, with an optional size suffix for byte-bound tests.
func renamedEvent(seq int64, size ...string) protocol.EventEnvelope {
	title := ""
	if len(size) > 0 {
		title = size[0]
	}
	envelope := control(protocol.EventSessionRenamed, map[string]any{"title": title + fmt.Sprint(seq)})
	envelope.Durable = protocol.NewOptDurableEventMeta(protocol.DurableEventMeta{
		AggregateID: protocol.ID(watchSession), Seq: seq, Version: protocol.EventVersion1,
	})
	return envelope
}

// envelopeWireSize is an envelope's encoded size on the wire.
func envelopeWireSize(envelope protocol.EventEnvelope) int64 {
	enc := new(jx.Encoder)
	envelope.Encode(enc)
	return int64(len(enc.Bytes()))
}

// seqOf decodes the sequence a buffered event's title carries.
func seqOf(buffer *clientkit.EventBuffer, index int) (int64, error) {
	var (
		found int64
		err   error
		pos   int
	)
	buffer.Each(func(envelope protocol.EventEnvelope) {
		if pos == index {
			var data protocol.SessionRenamedData
			if e := json.Unmarshal(envelope.Data, &data); e != nil {
				err = e
				return
			}
			digits := strings.TrimLeft(data.Title, "x")
			found, err = strconv.ParseInt(digits, 10, 64)
		}
		pos++
	})
	return found, err
}
