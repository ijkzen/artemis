package ui

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// draftTestSession is the session a draft's first prompt creates in these
// tests; its sync read is scripted so the row lands through the core.
const draftTestSession = "ses_0192f3a1-7b1c-7d2e-8f3a-1234567890ae"

// scriptDraftCreate scripts the create call and the new session's sync read.
func scriptDraftCreate(t *testing.T, h *desktopHarness, firstMessage string) {
	t.Helper()
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions", http.StatusCreated, fmt.Sprintf(
		`{"id":%q,"workspaceID":%q,"directory":"/repo","title":"","status":"idle","created":10,"updated":10}`,
		draftTestSession, wireWorkspace))
	h.fake.setSync(draftTestSession, fmt.Sprintf(`{
	  "session": {"id":%q,"workspaceID":%q,"directory":"/repo","title":"","status":"idle","depth":0,"created":10,"updated":10},
	  "watermark": 3,
	  "messages": [{"id":"msg_0192f3a1-7b1c-7d2e-8f3a-1234567890af","role":"user","text":%q,"status":"complete","created":10}],
	  "inbox": [], "questions": [], "todos": [], "compactions": []
	}`, draftTestSession, wireWorkspace, firstMessage))
}

// TestShellDraftRestoresAfterSwitchingSessions protects the in-memory draft:
// switching to a session and tapping New session again restores the text.
func TestShellDraftRestoresAfterSwitchingSessions(t *testing.T) {
	h := newDesktopHarness(t)
	h.tt.Frame()
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the draft composer: %v", err)
	}
	h.tt.Type("keep this draft")
	row, ok := h.tt.Access("Session Wire test")
	if !ok {
		t.Fatalf("the open session's row is missing: %q", h.tt.Texts())
	}
	h.tt.ClickAt(row.Bounds.X+40, row.Bounds.Y+row.Bounds.H/2)
	h.tt.Frame()
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("reopen the draft: %v", err)
	}
	h.tt.Frame()
	if got := h.d.composer.draft; got != "keep this draft" {
		t.Errorf("reopened draft = %q, want the earlier text", got)
	}
	if h.d.draftWorkspace != wireWorkspace {
		t.Errorf("reopened draft workspace = %q, want %q", h.d.draftWorkspace, wireWorkspace)
	}
}

// TestShellDraftUploadsAttachmentsAfterCreate protects the deferred upload:
// a draft holds local paths, and the send chain uploads them to the session
// its first prompt created.
func TestShellDraftUploadsAttachmentsAfterCreate(t *testing.T) {
	h := newDesktopHarness(t)
	scriptDraftCreate(t, h, "review the notes")
	path := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(path, []byte("hello"), 0o600); err != nil {
		t.Fatalf("write the attachment: %v", err)
	}
	h.d.cfg.PickFiles = func() ([]AttachedFile, error) {
		return []AttachedFile{{Name: "notes.md", Path: path}}, nil
	}
	h.tt.Frame()
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	if err := h.tt.Click("Add attachment"); err != nil {
		t.Fatalf("attach a draft file: %v", err)
	}
	h.tt.Frame()
	if hits := h.fake.postHits("/attachments"); hits != 0 {
		t.Fatalf("a draft uploaded before its session existed: %d", hits)
	}

	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the draft composer: %v", err)
	}
	h.tt.Type("review the notes")
	h.tt.Key(0, ui.KeyEnter)
	awaitPanel(t, h, func(_ *ui.Tester) bool { return h.fake.postHits("/prompt") == 1 }, "the first prompt")
	if hits := h.fake.postHits("/attachments"); hits != 1 {
		t.Fatalf("attachment uploads = %d, want one after the create", hits)
	}
	if body := h.fake.lastPost("/attachments"); !strings.Contains(body, draftTestSession) {
		t.Errorf("the upload did not name the created session: %s", body)
	}
	if body := h.fake.lastPost("/prompt"); !strings.Contains(body, "att_0192f3a0-7b1c-7d2e-8f3a-123456789abc") {
		t.Errorf("the prompt lost its attachment reference: %s", body)
	}
}

// TestShellDraftAppliesModelAndAgentBeforeThePrompt protects the ordering: a
// draft's picker choices are PATCHed onto the created session before its
// first prompt is admitted.
func TestShellDraftAppliesModelAndAgentBeforeThePrompt(t *testing.T) {
	h := newDesktopHarness(t)
	scriptDraftCreate(t, h, "plan the release")
	h.fake.setModels(`{"models":[{"id":"openai/gpt-test","providerID":"p_0192f3a0-7b1c-7d2e-8f3a-123456789abc","modelID":"gpt-test","name":"GPT Test","protocol":"openai_chat","available":true,"capabilities":{"tools":true,"input":["text"],"output":["text"]},"limits":{"context":4096,"input":4096,"output":1024},"variants":[]}]}`)
	h.d.wireComposerSources()
	h.tt.Frame()
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for len(h.d.modelsSource()) == 0 {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the model catalog never loaded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := h.tt.Click("Model: default"); err != nil {
		t.Fatalf("open the model picker: %v", err)
	}
	if err := h.tt.ChooseMenuItem("GPT Test"); err != nil {
		t.Fatalf("choose the model: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Agent: default"); err != nil {
		t.Fatalf("open the agent picker: %v", err)
	}
	if err := h.tt.ChooseMenuItem("Plan"); err != nil {
		t.Fatalf("choose the agent: %v", err)
	}
	h.tt.Frame()

	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the draft composer: %v", err)
	}
	h.tt.Type("plan the release")
	h.tt.Key(0, ui.KeyEnter)
	awaitPanel(t, h, func(_ *ui.Tester) bool { return h.fake.postHits("/prompt") == 1 }, "the first prompt")

	bodies := h.fake.postBodies("/" + draftTestSession)
	if len(bodies) != 2 {
		t.Fatalf("session updates = %d, want the model and agent picks: %v", len(bodies), bodies)
	}
	if !strings.Contains(bodies[0], `"model":"openai/gpt-test"`) {
		t.Errorf("the model pick did not reach the session first: %s", bodies[0])
	}
	if !strings.Contains(bodies[1], `"agent":"plan"`) {
		t.Errorf("the agent pick did not reach the session: %s", bodies[1])
	}
	create := h.fake.requestOrder("POST /api/v1/sessions")
	update := h.fake.requestOrder("PATCH /api/v1/sessions/" + draftTestSession)
	prompt := h.fake.requestOrder("POST /api/v1/sessions/" + draftTestSession + "/prompt")
	if create < 0 || update < 0 || prompt < 0 || create >= update || update >= prompt {
		t.Errorf("request order create=%d update=%d prompt=%d, want create < update < prompt", create, update, prompt)
	}
}
