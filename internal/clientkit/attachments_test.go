package clientkit_test

import (
	"context"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// A new session POSTs to /api/v1/sessions and decodes the created session.
func TestConnectionCreateSession(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/sessions", http.StatusCreated,
		`{"id":"`+watchSession+`","workspaceID":"ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc","directory":"/repo","title":"New","status":"idle","created":5,"updated":5}`)
	conn := newCmdConn(t, fake)

	session, err := conn.CreateSession(context.Background(), &protocol.CreateSessionRequest{
		WorkspaceID: protocol.ID("ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"),
		Title:       protocol.NewOptString("New"),
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if session.Title != "New" {
		t.Fatalf("session title = %q, want New", session.Title)
	}
	body := fake.lastPost("/sessions")
	if !strings.Contains(body, "ws_0192f3a0") {
		t.Errorf("the request body lost the workspace: %s", body)
	}
}

// An attachment upload is one multipart body with one file part and the
// session ID, and decodes the stored attachment.
func TestConnectionUploadAttachment(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/attachments", http.StatusCreated,
		`{"id":"att_0192f3a0-7b1c-7d2e-8f3a-123456789abc","filename":"notes.md","mime":"text/markdown","size":5,"sha256":"aa","kind":"text"}`)
	conn := newCmdConn(t, fake)

	attachment, err := conn.UploadAttachment(context.Background(), protocol.ID(watchSession),
		"notes.md", "text/markdown", strings.NewReader("hello"))
	if err != nil {
		t.Fatalf("UploadAttachment: %v", err)
	}
	if attachment.Filename != "notes.md" || attachment.Size != 5 {
		t.Fatalf("attachment = %+v", attachment)
	}

	// The body is a multipart form with one file part and the session ID.
	body := fake.lastPost("/attachments")
	_, params, err := mime.ParseMediaType(fake.lastContentType("/attachments"))
	if err != nil {
		t.Fatalf("the upload carried no multipart content type: %v", err)
	}
	boundary := params["boundary"]
	if boundary == "" || !strings.Contains(body, boundary) {
		t.Fatalf("the upload body is not the announced multipart: %q", boundary)
	}
	if !strings.Contains(body, `name="file"`) || !strings.Contains(body, "hello") {
		t.Errorf("the upload lost the file part: %s", body)
	}
	if !strings.Contains(body, `name="sessionID"`) || !strings.Contains(body, watchSession) {
		t.Errorf("the upload lost the session ID: %s", body)
	}
}

// A filename carrying CR or LF cannot inject or break the part header: the
// breaks are neutralized and the body stays one well-formed multipart form
// whose file part names the neutralized filename.
func TestConnectionUploadAttachmentNeutralizesLineBreaksInTheFilename(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/attachments", http.StatusCreated,
		`{"id":"att_0192f3a0-7b1c-7d2e-8f3a-123456789abc","filename":"evil.md","mime":"text/markdown","size":5,"sha256":"aa","kind":"text"}`)
	conn := newCmdConn(t, fake)

	_, err := conn.UploadAttachment(context.Background(), protocol.ID(watchSession),
		"evil\r\nX-Injected: 1\r\nnotes.md", "text/markdown", strings.NewReader("hello"))
	if err != nil {
		t.Fatalf("UploadAttachment: %v", err)
	}

	// The raw breaks never reached the part header.
	body := fake.lastPost("/attachments")
	if strings.Contains(body, "\nX-Injected") || strings.Contains(body, "\rX-Injected") {
		t.Errorf("the filename injected a part header: %s", body)
	}

	// The form still parses, and the file part names the neutralized
	// filename.
	_, params, err := mime.ParseMediaType(fake.lastContentType("/attachments"))
	if err != nil {
		t.Fatalf("the upload carried no multipart content type: %v", err)
	}
	form, err := multipart.NewReader(strings.NewReader(body), params["boundary"]).ReadForm(int64(len(body)) + 1)
	if err != nil {
		t.Fatalf("the upload is not a parseable multipart form: %v", err)
	}
	files := form.File["file"]
	if len(files) != 1 {
		t.Fatalf("the form carries %d file parts, want 1", len(files))
	}
	if got := files[0].Filename; got != "evil  X-Injected: 1  notes.md" {
		t.Errorf("file part name = %q, want the neutralized filename", got)
	}
	if got := form.Value["sessionID"]; len(got) != 1 || got[0] != watchSession {
		t.Errorf("sessionID field = %v, want the session", got)
	}
}
