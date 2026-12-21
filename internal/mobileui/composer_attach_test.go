package mobileui

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// TestMobileSystemPickerUploadsSessionFiles protects the production attach
// path (no injected PickFiles): tapping the composer's attach action opens
// the multi-select system document picker, uploads the chosen local files to
// the open session off the UI thread, lands them as server-reference chips,
// and sends those references with the prompt.
func TestMobileSystemPickerUploadsSessionFiles(t *testing.T) {
	h := newMobileHarness(t)
	path := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(path, []byte("hello attachment"), 0o600); err != nil {
		t.Fatalf("write the file: %v", err)
	}
	h.fake.setRoute(http.MethodPost, "/api/v1/attachments", http.StatusOK,
		`{"id":"att_sys_pick","filename":"notes.md","mime":"text/markdown","size":17,"sha256":"ab","kind":"text"}`)
	optsCh := make(chan mygo.OpenDialogOptions, 1)
	h.m.openFileDialog = func(o mygo.OpenDialogOptions) ([]string, error) {
		optsCh <- o
		return []string{path}, nil
	}

	h.tt.Frame()
	if err := h.tt.Click("Add attachment"); err != nil {
		t.Fatalf("tap Add attachment: %v", err)
	}
	var opts mygo.OpenDialogOptions
	select {
	case opts = <-optsCh:
	case <-time.After(2 * time.Second):
		t.Fatal("the system document picker never opened")
	}
	if !opts.Multiple || opts.Title != "Attach files" {
		t.Errorf("dialog options = %+v, want Multiple=true Title=%q", opts, "Attach files")
	}

	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("notes.md") },
		"the uploaded attachment chip")
	files := h.composerFiles()
	if len(files) != 1 || files[0].Ref.AttachmentID != "att_sys_pick" || files[0].Path != "" || files[0].Mime != "text/markdown" {
		t.Fatalf("composer attachments after picker upload = %+v, want the uploaded reference", files)
	}
	if got := h.fake.postHits("/attachments"); got != 1 {
		t.Fatalf("attachment upload POSTs = %d, want 1", got)
	}

	h.m.composer.setPrompt("please read this")
	h.tt.Frame()
	if err := h.tt.Click("Queue message"); err != nil {
		t.Fatalf("send prompt with attachment: %v", err)
	}
	awaitDraft(t, h, func() bool { return h.fake.postHits("/prompt") == 1 }, "the prompt carrying the attachment")
	if body := h.fake.lastPost("/prompt"); !strings.Contains(body, `"att_sys_pick"`) {
		t.Errorf("prompt omitted the uploaded attachment reference: %s", body)
	}
}

// TestMobileSystemPickerDraftUploadsOnFirstSend protects the draft contract
// for picked files: choosing a file in a new-session draft shows a local-path
// chip without uploading before a session exists, and sending the first
// prompt creates the session, uploads the file, and sends its reference.
func TestMobileSystemPickerDraftUploadsOnFirstSend(t *testing.T) {
	h := newMobileHarness(t)
	path := filepath.Join(t.TempDir(), "draft-notes.md")
	if err := os.WriteFile(path, []byte("draft body"), 0o600); err != nil {
		t.Fatalf("write the draft file: %v", err)
	}
	h.m.openFileDialog = func(mygo.OpenDialogOptions) ([]string, error) {
		return []string{path}, nil
	}
	h.m.openDraft(wireWorkspace)
	h.tt.Frame()
	if err := h.tt.Click("Add attachment"); err != nil {
		t.Fatalf("tap Add attachment on draft: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("draft-notes.md") },
		"the local draft attachment chip")
	files := h.composerFiles()
	if len(files) != 1 || files[0].Path != path || files[0].Ref.AttachmentID != "" {
		t.Fatalf("draft attachments before first send = %+v, want local path without a remote ref", files)
	}
	if got := h.fake.postHits("/attachments"); got != 0 {
		t.Fatalf("draft uploaded before session creation: %d attachment POSTs", got)
	}

	const draftSession = "ses_0192f3a1-7b1c-7d2e-8f3a-1234567890ab"
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions", http.StatusCreated, fmt.Sprintf(
		`{"id":%q,"workspaceID":%q,"directory":"/repo","title":"","status":"idle","created":10,"updated":10}`,
		draftSession, wireWorkspace))
	h.fake.setSync(draftSession, fmt.Sprintf(`{
	  "session": {"id":%q,"workspaceID":%q,"directory":"/repo","title":"","status":"idle","depth":0,"created":10,"updated":10},
	  "watermark": 3,
	  "messages": [{"id":"msg_0192f3a1-7b1c-7d2e-8f3a-1234567890ac","role":"user","text":"review this file","status":"complete","created":10}],
	  "inbox": [], "questions": [], "todos": [], "compactions": []
	}`, draftSession, wireWorkspace))
	h.fake.setRoute(http.MethodPost, "/api/v1/attachments", http.StatusOK,
		`{"id":"att_draft_pick","filename":"draft-notes.md","mime":"text/markdown","size":10,"sha256":"ab","kind":"text"}`)

	h.m.composer.setPrompt("review this file")
	h.tt.Frame()
	if err := h.tt.Click("Send"); err != nil {
		t.Fatalf("send first prompt with attachment: %v", err)
	}
	awaitDraft(t, h, func() bool { return h.fake.postHits("/prompt") == 1 }, "the draft's first prompt")
	if got := h.fake.postHits("/attachments"); got != 1 {
		t.Errorf("draft first-send attachment uploads = %d, want 1", got)
	}
	if body := h.fake.lastPost("/prompt"); !strings.Contains(body, `"att_draft_pick"`) ||
		!strings.Contains(body, "review this file") {
		t.Errorf("first prompt body = %s, want uploaded attachment id and draft text", body)
	}
}

// TestMobileSystemPickerCancelAddsNothing protects the cancel branch: a
// dismissed system picker returns no paths, leaving the composer and the
// upload endpoint untouched.
func TestMobileSystemPickerCancelAddsNothing(t *testing.T) {
	h := newMobileHarness(t)
	called := make(chan struct{}, 1)
	h.m.openFileDialog = func(mygo.OpenDialogOptions) ([]string, error) {
		called <- struct{}{}
		return nil, nil
	}
	h.tt.Frame()
	if err := h.tt.Click("Add attachment"); err != nil {
		t.Fatalf("tap Add attachment: %v", err)
	}
	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("the picker was not invoked")
	}
	for range 5 {
		h.tt.Advance(20 * time.Millisecond)
		h.tt.Frame()
	}
	if files := h.composerFiles(); len(files) != 0 {
		t.Errorf("cancelled picker added attachments: %+v", files)
	}
	if got := h.fake.postHits("/attachments"); got != 0 {
		t.Errorf("cancelled picker triggered %d uploads", got)
	}
}

func (h *mobileHarness) composerFiles() []AttachedFile {
	h.m.viewMu.Lock()
	defer h.m.viewMu.Unlock()
	return cloneAttachments(h.m.composer.attachments)
}
