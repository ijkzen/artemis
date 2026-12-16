package ui

import (
	"os"
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestSnapshotProviderReview writes the Providers page's states as PNGs for a
// human or agent to inspect before a change ships. It writes nothing unless
// ARTEMIS_UI_SNAPSHOT names an output directory.
func TestSnapshotProviderReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h, tt := providerLayoutHarness(t)

	writeSnapshot(t, dir, "provider-detail-light.png", tt)
	tt.SetDark(true)
	tt.Frame()
	writeSnapshot(t, dir, "provider-detail-dark.png", tt)
	if err := tt.Click("OpenAI Chat"); err != nil {
		t.Fatalf("open the protocol menu in the dark theme: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Anthropic Messages") },
		"the protocol menu in the dark theme")
	overlaySettle(tt)
	writeSnapshot(t, dir, "provider-protocol-menu-dark.png", tt)
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	tt.SetDark(false)
	tt.Frame()

	tt.SetSize(960, 1000)
	tt.Frame()
	writeSnapshot(t, dir, "provider-detail-960-light.png", tt)
	// The settings page's measured width is 840; the taller tester reaches
	// the lower controls, but the review still needs the shipped height.
	tt.SetSize(providerLayoutWindowWidth, 600)
	tt.Frame()
	writeSnapshot(t, dir, "provider-detail-600-light.png", tt)
	tt.SetSize(providerLayoutWindowWidth, 1000)
	tt.Frame()

	// The protocol menu: it takes the width of the field it edits.
	if err := tt.Click("OpenAI Chat"); err != nil {
		t.Fatalf("open the protocol menu: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Anthropic Messages") },
		"the protocol menu")
	overlaySettle(tt)
	writeSnapshot(t, dir, "provider-protocol-menu-light.png", tt)
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// A search that matches nothing: the list's empty state.
	clickField(t, tt, "Search providers")
	tt.Type("zzz")
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "No matching providers")
	}, "the provider search empty state")
	writeSnapshot(t, dir, "provider-search-none-light.png", tt)
	h.d.providerSearch = ""
	tt.Frame()

	// The add-provider form.
	if err := tt.Click("Add provider"); err != nil {
		t.Fatalf("open the add-provider form: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "New provider") },
		"the add-provider form")
	writeSnapshot(t, dir, "provider-add-light.png", tt)
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("close the add-provider form: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Base URL") },
		"the provider detail after cancelling")

	// The model dialog with a smart match.
	if err := tt.Click("Add model"); err != nil {
		t.Fatalf("open the model dialog: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Model ID") },
		"the model dialog")
	overlaySettle(tt)
	clickField(t, tt, "Model ID")
	tt.Type("claude-sonnet-4-5")
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Matched anthropic/claude-sonnet-4-5")
	}, "the smart match")
	writeSnapshot(t, dir, "provider-model-dialog-light.png", tt)
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// The delete confirmation, reached through the header's actions menu.
	if err := tt.Click("More"); err != nil {
		t.Fatalf("open the provider actions menu: %v", err)
	}
	if err := tt.ChooseMenuItem("Delete"); err != nil {
		t.Fatalf("choose the delete action: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), `Delete provider "Gateway"?`)
	}, "the delete confirmation")
	overlaySettle(tt)
	writeSnapshot(t, dir, "provider-delete-dialog-light.png", tt)
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// 200% text: the same page with the header actions still reachable.
	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	writeSnapshot(t, dir, "provider-detail-text-200.png", tt)

	// The model dialog at 200% text is the modal equivalent: labels and
	// actions must stay inside the dialog.
	if err := tt.Click("Add model"); err != nil {
		t.Fatalf("open the model dialog at 200%% text: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Model ID") },
		"the model dialog at 200% text")
	overlaySettle(tt)
	writeSnapshot(t, dir, "provider-model-dialog-text-200.png", tt)
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// The save feedback's failure state: a write the server refuses stays in
	// the pane's bottom bar with a retry.
	fake := h.fake
	fake.setRoute("PUT", "/api/v1/providers/gateway", 409,
		`{"error":{"type":"api","code":"provider_conflict","message":"moved","status":409}}`)
	clickField(t, tt, "Name")
	tt.Type(" again")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Failed to save Gateway") },
		"the failure feedback")
	writeSnapshot(t, dir, "provider-save-failed-light.png", tt)
}
