package mobileui

import (
	"strings"
	"testing"
	"time"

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

// /plan and /build are local command rows (not agent profile rows) that
// switch a draft's pending agent and an open session's sticky server agent.
func TestMobileSlashPlanAndBuildCommandsSwitchAgent(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", 200, `{"revision":"cfg_2","scope":"global",
		"sources":[],"diagnostics":[],"values":{"defaultAgent":"plan"},"updated":1}`)

	// Panel rows: /plan and /build arrive as local command actions and no
	// agent-profile rows exist in the panel.
	h.m.composer.setPrompt("/pl")
	entries := h.m.composer.slashEntries()
	foundPlan := false
	for _, e := range entries {
		if e.Kind == clientui.SlashKindCommand && e.ID == "plan" && e.Run != nil {
			foundPlan = true
		}
	}
	if !foundPlan {
		t.Fatalf("slash panel has no local /plan command row: %+v", entries)
	}

	h.m.openDraft(wireWorkspace)
	h.m.composer.Reset()
	h.tt.Frame()
	if got := h.m.liveAgent(); got != "build" {
		t.Fatalf("fresh draft liveAgent = %q, want build ignoring defaultAgent", got)
	}
	for _, a := range h.m.slashActions() {
		if a.ID == "plan" {
			a.Run()
		}
	}
	h.tt.Frame()
	if got := h.m.liveAgent(); got != "plan" {
		t.Errorf("after /plan draft liveAgent = %q, want plan", got)
	}
	for _, a := range h.m.slashActions() {
		if a.ID == "build" {
			a.Run()
		}
	}
	if got := h.m.liveAgent(); got != "build" {
		t.Errorf("after /build draft liveAgent = %q, want build", got)
	}
}

// On an existing session /plan and /build PATCH session.agent on the server
// (sticky) without posting a prompt.
func TestMobileSlashPlanAndBuildPatchOpenSession(t *testing.T) {
	h := newMobileHarness(t)
	for _, tc := range []struct {
		id   string
		want string
	}{{"plan", `"agent":"plan"`}, {"build", `"agent":"build"`}} {
		ran := false
		for _, a := range h.m.slashActions() {
			if a.ID == tc.id && a.Run != nil {
				a.Run()
				ran = true
			}
		}
		if !ran {
			t.Fatalf("no slash action %q", tc.id)
		}
		deadline := time.Now().Add(5 * time.Second)
		seen := false
		for time.Now().Before(deadline) {
			h.fake.mu.Lock()
			for _, body := range h.fake.posts["/"+wireSession] {
				if strings.Contains(body, tc.want) {
					seen = true
				}
			}
			h.fake.mu.Unlock()
			if seen {
				break
			}
			h.tt.Frame()
			time.Sleep(5 * time.Millisecond)
		}
		if !seen {
			t.Errorf("/%s never PATCHed the session agent %s", tc.id, tc.want)
		}
	}
	if got := h.fake.postHits("/prompt"); got != 0 {
		t.Errorf("switching agent on a session posted %d prompts, want 0", got)
	}
}
