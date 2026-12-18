package ui

import (
	"os"
	"testing"

	"github.com/egoist/mygo/ui"
)

// The Commands settings page's review shots: the listing at three scales and
// themes, then the edit form and the delete confirmation.
func TestSnapshotCommandsSettingsReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	h := newDesktopHarness(t)
	h.fake.setRoute("GET", commandDefinitionsPath(), 200, commandsWireList)
	h.fake.setRoute("PUT", commandItemPath("review"), 200, `{"id":"review",
		"description":"Reviews the working tree","argumentHint":"[scope]",
		"prompt":"Review the diff again.","scope":"global","source":"file",
		"path":"/commands/review.md","enabled":true}`)
	h.tt.Frame()
	if err := h.tt.Click("Settings"); err != nil {
		t.Fatalf("open the Settings page: %v", err)
	}
	if err := h.tt.Click("Commands"); err != nil {
		t.Fatalf("open the Commands category: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return textsContain(h.tt.Texts(), "Review the working tree")
	}, "the Commands listing")
	h.tt.Frame()
	writeSnapshot(t, dir, "commands-settings-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "commands-settings-dark.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.Frame()
	writeSnapshot(t, dir, "commands-settings-text-200.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{})
	h.tt.SetDark(false)
	h.tt.Frame()

	// The edit form replaces the listing in place, prefilled from it.
	if err := h.tt.Click("/review"); err != nil {
		t.Fatalf("the review row is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("Edit command")
	}, "the edit form")
	writeSnapshot(t, dir, "commands-settings-edit-light.png", h.tt)

	// The form's delete action opens the confirmation.
	if err := h.tt.Click("Delete"); err != nil {
		t.Fatalf("the delete trigger is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText(`Are you sure you want to delete the command "/review"?`)
	}, "the delete dialog")
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "commands-settings-delete-light.png", h.tt)
}
