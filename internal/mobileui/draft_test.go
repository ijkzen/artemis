package mobileui

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// awaitDraft frames the shell until want holds, the way the other mobile
// tests wait for a wire round trip to land.
func awaitDraft(t *testing.T, h *mobileHarness, want func() bool, describe string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		if want() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("never %s: %q", describe, h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestMobileNewSessionOpensADraftAndCreatesOnFirstMessage protects the draft
// contract: New session creates nothing on the server and adds no row; the
// first prompt creates the session, sends it, and titles the row with the
// message excerpt until the generated title arrives.
func TestMobileNewSessionOpensADraftAndCreatesOnFirstMessage(t *testing.T) {
	h := newMobileHarness(t)
	const draftSession = "ses_0192f3a1-7b1c-7d2e-8f3a-1234567890ab"
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions", http.StatusCreated, fmt.Sprintf(
		`{"id":%q,"workspaceID":%q,"directory":"/repo","title":"","status":"idle","created":10,"updated":10}`,
		draftSession, wireWorkspace))
	h.fake.setSync(draftSession, fmt.Sprintf(`{
	  "session": {"id":%q,"workspaceID":%q,"directory":"/repo","title":"","status":"idle","depth":0,"created":10,"updated":10},
	  "watermark": 3,
	  "messages": [{"id":"msg_0192f3a1-7b1c-7d2e-8f3a-1234567890ac","role":"user","text":"plan the release","status":"complete","created":10}],
	  "inbox": [], "questions": [], "todos": [], "compactions": []
	}`, draftSession, wireWorkspace))
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open the session list: %v", err)
	}
	h.tt.Frame()

	before := h.fake.postHits("/sessions")
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	h.tt.Frame()
	if got := h.fake.postHits("/sessions"); got != before {
		t.Fatalf("New session created a server session before the first message: %d", got)
	}
	if _, active := h.m.draftActive(); !active {
		t.Fatalf("the New session action did not open a draft: %q", h.tt.Texts())
	}
	if !h.tt.HasText("The session joins the list after you send the first message.") {
		t.Fatalf("the draft page is missing its hint: %q", h.tt.Texts())
	}

	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the draft composer: %v", err)
	}
	h.tt.Type("plan the release")
	if err := h.tt.Click("Send"); err != nil {
		t.Fatalf("send the first prompt: %v", err)
	}
	awaitDraft(t, h, func() bool { return h.fake.postHits("/sessions") == before+1 },
		"the first prompt to create the session")
	if body := h.fake.lastPost("/sessions"); !strings.Contains(body, `"workspaceID":"`+wireWorkspace+`"`) {
		t.Errorf("the created session used the wrong project: %s", body)
	}
	awaitDraft(t, h, func() bool { return h.fake.postHits("/prompt") == 1 }, "the first prompt")
	if body := h.fake.lastPost("/prompt"); !strings.Contains(body, `"plan the release"`) {
		t.Errorf("the first prompt did not reach the server: %s", body)
	}
	awaitDraft(t, h, func() bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return h.m.activeSessionID == draftSession
	}, "the draft's session to open")

	if err := h.tt.Click("Back"); err != nil {
		t.Fatalf("return to the session list: %v", err)
	}
	awaitDraft(t, h, func() bool {
		_, ok := h.tt.Access("Session plan the release")
		return ok
	}, "the sidebar row's provisional title")
}

// TestMobileDraftRestoresAfterBack protects the in-memory draft: backing out
// of the page and tapping New session again restores the text.
func TestMobileDraftRestoresAfterBack(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open the session list: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the draft composer: %v", err)
	}
	h.tt.Type("keep this draft")
	if err := h.tt.Click("Back"); err != nil {
		t.Fatalf("back out of the draft: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("reopen the draft: %v", err)
	}
	h.tt.Frame()
	if got := h.m.composer.prompt(); got != "keep this draft" {
		t.Errorf("reopened draft = %q, want the earlier text", got)
	}
	if _, active := h.m.draftActive(); !active {
		t.Errorf("reopening New session did not land on the draft page")
	}
}

// TestMobileDraftSurvivesAFailedCreate protects the failure path: a session
// the create call never made leaves the draft's text and page intact.
func TestMobileDraftSurvivesAFailedCreate(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions", http.StatusInternalServerError,
		`{"error":{"type":"api","code":"internal","message":"no","status":500}}`)
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open the session list: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the draft composer: %v", err)
	}
	h.tt.Type("keep this draft")
	if err := h.tt.Click("Send"); err != nil {
		t.Fatalf("send the first prompt: %v", err)
	}
	awaitDraft(t, h, func() bool {
		h.m.viewMu.Lock()
		defer h.m.viewMu.Unlock()
		return h.m.composer.error != ""
	}, "the create failure")
	h.m.viewMu.Lock()
	draft := h.m.composer.prompt()
	h.m.viewMu.Unlock()
	if draft != "keep this draft" {
		t.Errorf("the failed send lost the draft: %q", draft)
	}
	if _, active := h.m.draftActive(); !active {
		t.Errorf("the draft page closed on failure")
	}
}
