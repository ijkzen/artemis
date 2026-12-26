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

// TestDraftGreetingBuckets protects the greeting's hour boundaries: the
// draft page switches at 5, 9, 12, 14, 18, and 23, as the reference page.
func TestDraftGreetingBuckets(t *testing.T) {
	t.Parallel()
	cases := []struct {
		hour int
		key  string
	}{
		{0, "shell.draft.greeting.lateNight"},
		{4, "shell.draft.greeting.lateNight"},
		{5, "shell.draft.greeting.morningEarly"},
		{8, "shell.draft.greeting.morningEarly"},
		{9, "shell.draft.greeting.morning"},
		{11, "shell.draft.greeting.morning"},
		{12, "shell.draft.greeting.noon"},
		{13, "shell.draft.greeting.noon"},
		{14, "shell.draft.greeting.afternoon"},
		{17, "shell.draft.greeting.afternoon"},
		{18, "shell.draft.greeting.evening"},
		{22, "shell.draft.greeting.evening"},
		{23, "shell.draft.greeting.lateNight"},
	}
	for _, tc := range cases {
		now := time.Date(2026, time.December, 10, tc.hour, 30, 0, 0, time.Local)
		if got := greetingKeyForTime(now); got != tc.key {
			t.Errorf("hour %d = %q, want %q", tc.hour, got, tc.key)
		}
	}
	// The open draft wakes at the next boundary: 18:00 the same day, and
	// 05:00 the next day after the last boundary.
	evening := time.Date(2026, time.December, 10, 17, 30, 0, 0, time.Local)
	if got, want := nextGreetingBoundary(evening), time.Date(2026, time.December, 10, 18, 0, 0, 0, time.Local); !got.Equal(want) {
		t.Errorf("next boundary at 17:30 = %v, want %v", got, want)
	}
	late := time.Date(2026, time.December, 10, 23, 30, 0, 0, time.Local)
	if got, want := nextGreetingBoundary(late), time.Date(2026, time.December, 11, 5, 0, 0, 0, time.Local); !got.Equal(want) {
		t.Errorf("next boundary at 23:30 = %v, want %v", got, want)
	}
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
	if got := h.d.composer.prompt(); got != "keep this draft" {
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
	h.fake.setModels(`{"models":[
		{"id":"openai/gpt-test","providerID":"openai","modelID":"gpt-test","name":"GPT Test","protocol":"openai_chat","available":true,"capabilities":{"tools":true,"input":["text"],"output":["text"]},"limits":{"context":4096,"input":4096,"output":1024},"variants":[]},
		{"id":"openai/gpt-other","providerID":"openai","modelID":"gpt-other","name":"GPT Other","protocol":"openai_chat","available":true,"capabilities":{"tools":true,"input":["text"],"output":["text"]},"limits":{"context":4096,"input":4096,"output":1024},"variants":[]}
	],"diagnostics":[]}`)
	forgetFetchedModels(h.d)
	h.d.wireComposerSources()
	h.tt.Frame()
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for len(h.d.modelsSource()) != 2 {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the model catalog never loaded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	clickLabelled(t, h.tt, "Model: ")
	h.tt.Frame()
	overlaySettle(h.tt)
	overlaySettle(h.tt)
	if err := h.tt.Click("GPT Other"); err != nil {
		t.Fatalf("choose the model: %v", err)
	}
	h.tt.Frame()
	// Dismiss the still-open model popover and switch the draft to Plan via
	// the /plan slash command (the agent dropdown no longer exists).
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus composer for /plan: %v", err)
	}
	h.tt.Type("/plan")
	h.tt.Frame()
	if err := h.tt.Click("/plan"); err != nil {
		t.Fatalf("choose the /plan command: %v", err)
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
	if !strings.Contains(bodies[0], `"model":"openai/gpt-other"`) {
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
