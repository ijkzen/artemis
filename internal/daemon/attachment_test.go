package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

// attachmentEnv is a running embedded server plus the generated client and the
// HTTP endpoint used for the multipart routes.
type attachmentEnv struct {
	server *daemon.Server
	api    *protocol.Client
	http   *httptest.Server
	token  string
	logs   *lockedBuffer
}

// bearerTransport adds the local token to every generated-client request.
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (t *bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(clone)
}

func newAttachmentEnv(t *testing.T, model provider.Provider) *attachmentEnv {
	t.Helper()
	logWriter := &lockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logWriter, &slog.HandlerOptions{Level: slog.LevelDebug}))
	server := startTestServer(t, daemon.Options{
		StateDir: t.TempDir(),
		Logger:   logger,
		Agent:    agent.Options{Provider: model},
	})
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)

	api, err := protocol.NewClient(httpServer.URL, protocol.WithClient(&http.Client{
		Transport: &bearerTransport{token: server.LocalToken(), base: http.DefaultTransport},
	}))
	if err != nil {
		t.Fatalf("protocol.NewClient: %v", err)
	}
	return &attachmentEnv{server: server, api: api, http: httpServer, token: server.LocalToken(), logs: logWriter}
}

// lockedBuffer collects log output for the redaction assertion.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (e *attachmentEnv) workspaceAndSession(t *testing.T, root string) *protocol.Session {
	t.Helper()
	ctx := context.Background()
	workspace, err := e.api.CreateWorkspace(ctx, &protocol.CreateWorkspaceRequest{Root: protocol.NewOptString(root)})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := e.api.CreateSession(ctx, &protocol.CreateSessionRequest{WorkspaceID: workspace.ID})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return session
}

// prompt admits one prompt through the generated client.
func (e *attachmentEnv) prompt(t *testing.T, sessionID protocol.ID, text string, attachments []protocol.ID) (*protocol.Prompt, error) {
	t.Helper()
	body := &protocol.PromptRequest{Text: protocol.NewOptString(text)}
	for _, attachmentID := range attachments {
		body.Attachments = append(body.Attachments, protocol.AttachmentRef{AttachmentID: attachmentID})
	}
	return e.api.CreatePrompt(context.Background(), body, protocol.CreatePromptParams{ID: sessionID})
}

// upload posts one multipart attachment and returns the response.
func (e *attachmentEnv) upload(t *testing.T, sessionID protocol.ID, filename string, content []byte) *http.Response {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	if err := writer.WriteField("sessionID", string(sessionID)); err != nil {
		t.Fatalf("write sessionID: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, e.http.URL+"/api/v1/attachments", &body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := e.http.Client().Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	return resp
}

// do performs one authenticated request.
func (e *attachmentEnv) do(t *testing.T, method, path string, body io.Reader, contentType string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, e.http.URL+path, body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := e.http.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

func decodeAttachment(t *testing.T, resp *http.Response) *protocol.Attachment {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, body = %s", resp.StatusCode, body)
	}
	var attachment protocol.Attachment
	if err := json.NewDecoder(resp.Body).Decode(&attachment); err != nil {
		t.Fatalf("decode attachment: %v", err)
	}
	return &attachment
}

func waitSettled(t *testing.T, env *attachmentEnv, sessionID protocol.ID) {
	t.Helper()
	// Windows race-detector CI runs many servers concurrently; give the loop a
	// generous budget and bound each HTTP sync so one stalled request cannot
	// consume the whole deadline invisibly.
	deadline := time.Now().Add(60 * time.Second)
	var lastErr error
	lastStatus := protocol.ExecutionStatus("")
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		sync, err := env.api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: sessionID})
		cancel()
		lastErr = err
		if err == nil {
			execution, ok := sync.Execution.Get()
			if !ok {
				lastStatus = ""
			} else {
				lastStatus = execution.Status
				if execution.Status != protocol.ExecutionStatusRunning {
					return
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("session did not settle (last status %q, last sync error %v)\nlogs:\n%s",
		lastStatus, lastErr, env.logs.String())
}

func TestUploadDownloadAndDelete(t *testing.T) {
	t.Parallel()

	env := newAttachmentEnv(t, fake.New())
	session := env.workspaceAndSession(t, t.TempDir())
	attachment := decodeAttachment(t, env.upload(t, session.ID, "hello.txt", []byte("hello attachment")))
	if attachment.Filename != "hello.txt" || string(attachment.Kind) != "text" ||
		attachment.Mime != "text/plain" || attachment.Size != 16 {
		t.Errorf("attachment = %+v", attachment)
	}
	if len(attachment.SHA256) != 64 {
		t.Errorf("sha256 = %q", attachment.SHA256)
	}

	resp := env.do(t, http.MethodGet, "/api/v1/attachments/"+string(attachment.ID), nil, "")
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("download status = %d, body = %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
		t.Errorf("Content-Type = %q", got)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", got)
	}
	if got := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(got, "attachment;") ||
		!strings.Contains(got, "hello.txt") {
		t.Errorf("Content-Disposition = %q", got)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "hello attachment" {
		t.Errorf("download body = %q", body)
	}

	if resp := env.do(t, http.MethodDelete, "/api/v1/attachments/"+string(attachment.ID), nil, ""); resp.StatusCode != http.StatusNoContent {
		t.Errorf("delete status = %d", resp.StatusCode)
	}
	resp = env.do(t, http.MethodGet, "/api/v1/attachments/"+string(attachment.ID), nil, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("deleted download status = %d, want 404", resp.StatusCode)
	}
	_ = resp.Body.Close()
}

func TestUploadRejectsOversizedContent(t *testing.T) {
	t.Parallel()

	env := newAttachmentEnv(t, fake.New())
	session := env.workspaceAndSession(t, t.TempDir())
	resp := env.upload(t, session.ID, "huge.bin", bytes.Repeat([]byte{0xAB}, 20<<20+1))
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, body = %s", resp.StatusCode, body)
	}
	body, _ := io.ReadAll(resp.Body)
	if code := decodeErrorCode(t, body); code != "payload_too_large" {
		t.Errorf("code = %q, want payload_too_large", code)
	}
}

func TestIdenticalUploadsShareOneDigest(t *testing.T) {
	t.Parallel()

	env := newAttachmentEnv(t, fake.New())
	session := env.workspaceAndSession(t, t.TempDir())
	first := decodeAttachment(t, env.upload(t, session.ID, "one.txt", []byte("same bytes")))
	second := decodeAttachment(t, env.upload(t, session.ID, "two.txt", []byte("same bytes")))
	if first.SHA256 != second.SHA256 {
		t.Errorf("digests differ: %s vs %s", first.SHA256, second.SHA256)
	}
	if first.ID == second.ID {
		t.Errorf("attachments were collapsed; metadata is per upload")
	}
}

func TestPromptAttachmentsReachTheProviderAndAreReferenced(t *testing.T) {
	t.Parallel()

	model := fake.New(fake.Step{Deltas: []string{"seen"}})
	env := newAttachmentEnv(t, model)
	session := env.workspaceAndSession(t, t.TempDir())
	attachment := decodeAttachment(t, env.upload(t, session.ID, "notes.txt", []byte("attachment body")))

	prompt, err := env.prompt(t, session.ID, "read this", []protocol.ID{attachment.ID})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if len(prompt.Message.Attachments) != 1 || prompt.Message.Attachments[0].ID != attachment.ID {
		t.Errorf("prompt message attachments = %+v", prompt.Message.Attachments)
	}
	waitSettled(t, env, session.ID)

	requests := model.Requests()
	if len(requests) == 0 {
		t.Fatal("provider was never called")
	}
	user := requests[0].Messages[0]
	if len(user.Parts) != 1 || user.Parts[0].Kind != provider.ContentText ||
		user.Parts[0].Text != "attachment body" || user.Parts[0].Filename != "notes.txt" {
		t.Errorf("provider user parts = %+v", user.Parts)
	}

	syncState, err := env.api.GetSessionSync(context.Background(), protocol.GetSessionSyncParams{ID: session.ID})
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if len(syncState.Messages) == 0 || len(syncState.Messages[0].Attachments) != 1 {
		t.Errorf("sync message attachments = %+v", syncState.Messages)
	}

	if resp := env.do(t, http.MethodDelete, "/api/v1/attachments/"+string(attachment.ID), nil, ""); resp.StatusCode != http.StatusConflict {
		t.Errorf("delete referenced status = %d, want 409", resp.StatusCode)
	}
}

func TestAttachmentBytesNeverEnterLogsOrEvents(t *testing.T) {
	t.Parallel()

	const canary = "CANARY-91ff-attachment-bytes"
	model := fake.New()
	env := newAttachmentEnv(t, model)
	session := env.workspaceAndSession(t, t.TempDir())
	attachment := decodeAttachment(t, env.upload(t, session.ID, "secret.txt", []byte(canary)))
	if _, err := env.prompt(t, session.ID, "use it", []protocol.ID{attachment.ID}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitSettled(t, env, session.ID)

	resp := env.do(t, http.MethodGet,
		fmt.Sprintf("/api/v1/sessions/%s/log?after=0&follow=false", session.ID), nil, "")
	defer func() { _ = resp.Body.Close() }()
	events, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("log status = %d, body = %s", resp.StatusCode, events)
	}
	if !bytes.Contains(events, []byte(protocol.EventMessageCreated)) {
		t.Fatalf("log has no message.created event:\n%s", events)
	}
	if bytes.Contains(events, []byte(canary)) {
		t.Errorf("event log carries attachment bytes")
	}

	// The upload and request paths must never log the payload either.
	if logs := env.logs.String(); strings.Contains(logs, canary) {
		t.Errorf("server logs carry attachment bytes")
	}
}

func TestReadImageFlowsIntoTheNextProviderRequest(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	imageData := tinyPNG(t)
	if err := os.WriteFile(filepath.Join(root, "logo.png"), imageData, 0o600); err != nil {
		t.Fatalf("write image: %v", err)
	}
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{ID: "call_1", Name: "read", Input: `{"path":"logo.png"}`}}},
		fake.Step{Deltas: []string{"done"}},
	)
	env := newAttachmentEnv(t, model)
	session := env.workspaceAndSession(t, root)
	if _, err := env.prompt(t, session.ID, "look", nil); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitSettled(t, env, session.ID)

	requests := model.Requests()
	if len(requests) < 2 {
		t.Fatalf("provider calls = %d, want a tool round and a follow-up", len(requests))
	}
	var toolMessage *provider.Message
	for i := range requests[1].Messages {
		if requests[1].Messages[i].Role == provider.RoleTool {
			toolMessage = &requests[1].Messages[i]
		}
	}
	if toolMessage == nil {
		t.Fatalf("follow-up request has no tool message: %+v", requests[1].Messages)
	}
	if len(toolMessage.Parts) != 1 || toolMessage.Parts[0].Kind != provider.ContentImage {
		t.Fatalf("tool parts = %+v, want one image", toolMessage.Parts)
	}
	part := toolMessage.Parts[0]
	if part.MIME != "image/png" || len(part.Data) == 0 {
		t.Errorf("image part = mime %q, %d bytes", part.MIME, len(part.Data))
	}
}

func TestDirectoryListingAttachment(t *testing.T) {
	t.Parallel()

	env := newAttachmentEnv(t, fake.New())
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := os.Mkdir(filepath.Join(root, "cmd"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	session := env.workspaceAndSession(t, root)

	payload := fmt.Sprintf(`{"sessionID":%q,"path":"."}`, session.ID)
	resp := env.do(t, http.MethodPost, "/api/v1/attachments/listing", strings.NewReader(payload), "application/json")
	attachment := decodeAttachment(t, resp)
	if string(attachment.Kind) != "directory" || attachment.Mime != "text/markdown" {
		t.Errorf("listing = %+v", attachment)
	}

	download := env.do(t, http.MethodGet, "/api/v1/attachments/"+string(attachment.ID), nil, "")
	defer func() { _ = download.Body.Close() }()
	body, _ := io.ReadAll(download.Body)
	for _, want := range []string{"a.txt (file, 1)", "cmd (directory,"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("listing missing %q:\n%s", want, body)
		}
	}
}

func TestPromptRejectsTooManyAttachments(t *testing.T) {
	t.Parallel()

	env := newAttachmentEnv(t, fake.New())
	session := env.workspaceAndSession(t, t.TempDir())
	ids := make([]protocol.ID, 9)
	for i := range ids {
		ids[i] = decodeAttachment(t, env.upload(t, session.ID, "part.txt", []byte("x"))).ID
	}
	_, err := env.prompt(t, session.ID, "too many", ids)
	var status *protocol.ErrorStatusCode
	if !errors.As(err, &status) {
		t.Fatalf("prompt error = %v, want an ErrorStatusCode", err)
	}
	if status.StatusCode != http.StatusBadRequest || status.Response.Error.Code != "too_many_attachments" {
		t.Errorf("error = %d %s, want 400 too_many_attachments",
			status.StatusCode, status.Response.Error.Code)
	}
}

func TestAttachmentFilenameIsSanitizedAndServedSafely(t *testing.T) {
	t.Parallel()

	env := newAttachmentEnv(t, fake.New())
	session := env.workspaceAndSession(t, t.TempDir())

	cases := []struct {
		uploaded string
		stored   string
	}{
		{"../../etc/passwd", "passwd"},
		{"..", "attachment"},
		{"pa\"ss\u00e9.txt", "pa\"ss\u00e9.txt"},
	}
	for _, tc := range cases {
		attachment := decodeAttachment(t, env.upload(t, session.ID, tc.uploaded, []byte("x")))
		if attachment.Filename != tc.stored {
			t.Errorf("uploaded %q stored as %q, want %q", tc.uploaded, attachment.Filename, tc.stored)
		}
		resp := env.do(t, http.MethodGet, "/api/v1/attachments/"+string(attachment.ID), nil, "")
		header := resp.Header.Get("Content-Disposition")
		_ = resp.Body.Close()
		if strings.ContainsAny(header, "\r\n") {
			t.Errorf("Content-Disposition carries a header injection: %q", header)
		}
		mediaType, params, err := mime.ParseMediaType(header)
		if err != nil {
			t.Fatalf("parse Content-Disposition %q: %v", header, err)
		}
		if mediaType != "attachment" || params["filename"] != tc.stored {
			t.Errorf("Content-Disposition = %q, want filename %q", header, tc.stored)
		}
	}
}

// tinyPNG returns a 2x2 PNG with recognizable bytes.
func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	for i := range img.Pix {
		img.Pix[i] = 0x40
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}
	return buf.Bytes()
}
