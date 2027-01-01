package mobileui

import (
	"github.com/egoist/mygo/ui"

	"net/http"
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
	h.tt.Advance(300 * time.Millisecond)
	h.tt.Frame()
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool {
		_, active := h.m.draftActive()
		return active
	}, "the prepared draft page")
	settleMobileRoute(h.tt)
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
