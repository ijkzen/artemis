package ui

import (
	"os"
	"testing"

	"github.com/egoist/mygo/ui"
)

// The Agents settings page's review shots: the listing at three scales and
// themes, then the edit dialog and the delete confirmation.
func TestSnapshotAgentsSettingsReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	h := newDesktopHarness(t)
	h.fake.setRoute("GET", agentsPath(), 200, agentsWireList)
	h.fake.setRoute("PUT", agentsItemPath("reviewer"), 200, `{"id":"reviewer","name":"reviewer",
		"description":"Reviews the working tree","prompt":"Inspect first.","model":"local/main",
		"mode":"subagent","tools":["read","edit"],"builtin":false,"scope":"global","source":"file","enabled":true}`)
	h.tt.Frame()
	if err := h.tt.Click("Settings"); err != nil {
		t.Fatalf("open the Settings page: %v", err)
	}
	if err := h.tt.Click("Agents"); err != nil {
		t.Fatalf("open the Agents category: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return textsContain(h.tt.Texts(), "The default coding agent with every tool.")
	}, "the Agents listing")
	h.tt.Frame()
	writeSnapshot(t, dir, "agents-settings-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "agents-settings-dark.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.Frame()
	writeSnapshot(t, dir, "agents-settings-text-200.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{})
	h.tt.SetDark(false)
	h.tt.Frame()

	// The edit view replaces the listing in place, prefilled from it.
	if err := h.tt.Click("Edit"); err != nil {
		t.Fatalf("the edit trigger is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("Edit agent")
	}, "the edit view")
	writeSnapshot(t, dir, "agents-settings-edit-light.png", h.tt)

	// The form's delete action opens the confirmation; the action sits
	// below the fold, so wheel it into view first.
	for i := 0; i < 12; i++ {
		info, ok := h.tt.AccessByRole(ui.RoleButton, "Delete")
		if ok && info.Bounds.H >= 20 && info.Bounds.Y+info.Bounds.H < 940 {
			break
		}
		h.tt.Scroll(400, 600, 0, 400)
		h.tt.Frame()
	}
	if err := h.tt.Click("Delete"); err != nil {
		t.Fatalf("the delete trigger is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText(`Delete agent "reviewer"?`)
	}, "the delete dialog")
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "agents-settings-delete-light.png", h.tt)
}
