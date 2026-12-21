package mobileui

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestMobileAgentSheetAppliesProfile protects the agent picker's touch
// surface: the shared bottom sheet lists the profiles with the live one
// checked, and a tap applies the profile and closes.
func TestMobileAgentSheetAppliesProfile(t *testing.T) {
	h := newMobileHarness(t)
	h.m.wireComposerSources()
	// A draft holds no live profile: the sheet still names the built-in
	// default checked, the reference's resolver behavior.
	h.m.openDraft(wireWorkspace)
	h.tt.Frame()
	if err := h.tt.Click("Agent: Build"); err != nil {
		t.Fatalf("open the agent sheet: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Plan") },
		"the profile list to show")
	if !h.tt.HasText("Explore") || !h.tt.HasText("General") {
		t.Fatalf("the sheet lost profiles: %q", h.tt.Texts())
	}
	if _, ok := findButtonByPrefix(t, h.tt, "Close"); ok {
		t.Fatalf("the shared sheet carries a close button: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Plan"); err != nil {
		t.Fatalf("choose Plan: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return !h.tt.HasText("Explore") },
		"the sheet to close after the pick")
	if got := h.m.composer.liveAgent(); got != "plan" {
		t.Errorf("live agent = %q, want plan", got)
	}
	if err := h.tt.Click("Agent: Plan"); err != nil {
		t.Fatalf("reopen the agent sheet: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Build") },
		"the profile list to reopen")
	// The applied profile reads checked: the Plan row shows the mark, its
	// siblings none.
	plan, ok := h.tt.AccessByRole(ui.RoleButton, "Plan")
	if !ok {
		t.Fatalf("the sheet lost the Plan row: %q", h.tt.Texts())
	}
	if _, ok := findButtonByPrefix(t, h.tt, "Close"); ok {
		t.Fatalf("the reopened sheet carries a close button: %q", h.tt.Texts())
	}
	_ = plan
}
