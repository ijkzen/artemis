package mobileui

import (
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientui"
)

const mobileWireConfigRevision = `{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":"project",` +
	`"workspaceID":"ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sources":[],"diagnostics":[],"values":{},"updated":7}`

// A second /compact tap while the first is still in flight is refused locally
// instead of racing the server's compacting reservation.
func TestMobileSlashCompactRejectsASecondInFlightRequest(t *testing.T) {
	h := newMobileHarness(t)
	h.m.mu.Lock()
	h.m.compacting = map[string]bool{wireSession: true}
	h.m.mu.Unlock()
	h.m.compactActiveSession()
	if got := h.fake.postHits("/compact"); got != 0 {
		t.Errorf("compact posts = %d, want none for a duplicate request", got)
	}
	if got := h.m.composer.notice; got != "composer.slash.compacting" {
		t.Errorf("notice = %q, want composer.slash.compacting", got)
	}
}

// Plan mode's /plan and /build local commands are absent from slashActions
// and from the rendered slash entries; /compact and /reload remain.
func TestMobileSlashHasNoPlanOrBuildCommands(t *testing.T) {
	h := newMobileHarness(t)

	h.m.composer.setPrompt("/p")
	entries := h.m.composer.slashEntries()
	ids := map[string]bool{}
	for _, a := range h.m.slashActions() {
		ids[a.ID] = true
		if a.ID == "plan" || a.ID == "build" {
			t.Errorf("mobile local slash action %q still present", a.ID)
		}
	}
	if !ids["reload"] {
		t.Errorf("mobile local /reload missing: %v", ids)
	}
	for id := range ids {
		if id != "compact" && id != "reload" {
			t.Errorf("unexpected mobile local slash action %q", id)
		}
	}
	for _, e := range entries {
		if e.Kind == clientui.SlashKindCommand && (e.ID == "plan" || e.ID == "build") && e.Run != nil {
			t.Errorf("mobile slash entries still list local %q command", e.ID)
		}
	}
}

// Drafts resolve to build even with defaultAgent=plan, and no slash action
// PATCHes session agent or posts a prompt.
func TestMobileSlashDoesNotSwitchSessionAgent(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", 200, `{"revision":"cfg_2","scope":"global",
		"sources":[],"diagnostics":[],"values":{"defaultAgent":"plan"},"updated":1}`)

	for _, a := range h.m.slashActions() {
		if a.ID != "compact" && a.ID != "reload" {
			t.Errorf("open-session slash action = %q, want only compact/reload", a.ID)
		}
	}
	h.m.openDraft(wireWorkspace)
	h.m.composer.Reset()
	h.tt.Frame()
	if got := h.m.liveAgent(); got != "build" {
		t.Errorf("draft liveAgent = %q, want build ignoring defaultAgent", got)
	}

	h.fake.mu.Lock()
	for _, body := range h.fake.posts["/"+wireSession] {
		if strings.Contains(body, `"agent":"plan"`) || strings.Contains(body, `"agent":"build"`) {
			h.fake.mu.Unlock()
			t.Errorf("unexpected session agent PATCH body: %s", body)
		}
	}
	h.fake.mu.Unlock()
	if got := h.fake.postHits("/prompt"); got != 0 {
		t.Errorf("slash panel posted %d prompts, want 0", got)
	}
}
