package ui

import (
	"os"
	"testing"

	"github.com/egoist/mygo/ui"
)

// The MCP settings page's review shots: the listing at three scales and
// themes, then the edit form, the delete confirmation, and the failed row's
// details popover; the empty workspace's dashed state closes the set.
func TestSnapshotMCPSettingsReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	h := newDesktopHarness(t)
	h.fake.setRoute("GET", mcpPath(), 200, mcpWireList)
	h.fake.setRoute("POST", mcpPath(), 200, mcpWireList)
	h.fake.setRoute("DELETE", mcpServerPath("filesystem"), 204, "")
	h.tt.Frame()
	if err := h.tt.Click("Settings"); err != nil {
		t.Fatalf("open the Settings page: %v", err)
	}
	if err := h.tt.Click("MCP servers"); err != nil {
		t.Fatalf("open the MCP category: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return textsContain(h.tt.Texts(), "Installed")
	}, "the MCP listing")
	h.tt.Frame()
	writeSnapshot(t, dir, "mcp-settings-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "mcp-settings-dark.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.Frame()
	writeSnapshot(t, dir, "mcp-settings-text-200.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{})
	h.tt.SetDark(false)
	h.tt.Frame()

	// The edit view replaces the listing in place, prefilled from it.
	if err := h.tt.Click("Edit filesystem"); err != nil {
		t.Fatalf("the edit trigger is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("Edit MCP server")
	}, "the edit view")
	writeSnapshot(t, dir, "mcp-settings-edit-light.png", h.tt)

	// The create view with the disclosure expanded: the env textarea's mono
	// placeholder and the two new controls.
	if err := h.tt.Click("Cancel"); err != nil {
		t.Fatalf("close the edit view: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("Installed")
	}, "the listing to return")
	if err := h.tt.Click("New"); err != nil {
		t.Fatalf("New is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("New MCP server")
	}, "the create view")
	if err := h.tt.Click("Environment variables (optional)"); err != nil {
		t.Fatalf("the disclosure toggle is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		_, ok := h.tt.AccessByRole(ui.RoleTextField, "Environment variables (optional)")
		return ok
	}, "the disclosure's textarea")
	writeSnapshot(t, dir, "mcp-settings-form-env-light.png", h.tt)
	if err := h.tt.Click("JSON"); err != nil {
		t.Fatalf("the JSON mode is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("Full configuration")
	}, "the JSON mode")
	writeSnapshot(t, dir, "mcp-settings-form-json-light.png", h.tt)

	// The form's delete action opens the confirmation.
	if err := h.tt.Click("Form"); err != nil {
		t.Fatalf("the form mode is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("Timeout (ms)") }, "the form mode")
	if err := h.tt.Click("Cancel"); err != nil {
		t.Fatalf("close the create view: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("Installed")
	}, "the listing to return")
	if err := h.tt.Click("Edit filesystem"); err != nil {
		t.Fatalf("the edit trigger is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("Edit MCP server")
	}, "the edit view")
	if err := h.tt.Click("Delete"); err != nil {
		t.Fatalf("the delete trigger is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText(`Delete MCP server "filesystem"?`)
	}, "the delete dialog")
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "mcp-settings-delete-light.png", h.tt)
	if err := h.tt.Click("Cancel"); err != nil {
		t.Fatalf("close the confirmation: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return !h.tt.HasText(`Delete MCP server "filesystem"?`)
	}, "the dialog to close")

	// Back in the listing, the failed row's details popover.
	if err := h.tt.Click("Cancel"); err != nil {
		t.Fatalf("close the edit view: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("Installed")
	}, "the listing to return")
	if err := h.tt.Click("Details"); err != nil {
		t.Fatalf("the details trigger is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("Error details")
	}, "the failure popover")
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "mcp-settings-failure-light.png", h.tt)
}

// TestSnapshotMCPSettingsEmptyReview renders the dashed empty state in both
// themes.
func TestSnapshotMCPSettingsEmptyReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	h := newDesktopHarness(t)
	h.fake.setRoute("GET", mcpPath(), 200, `{"servers":[]}`)
	h.tt.Frame()
	if err := h.tt.Click("Settings"); err != nil {
		t.Fatalf("open the Settings page: %v", err)
	}
	if err := h.tt.Click("MCP servers"); err != nil {
		t.Fatalf("open the MCP category: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("No MCP servers yet")
	}, "the empty state")
	h.tt.Frame()
	writeSnapshot(t, dir, "mcp-settings-empty-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "mcp-settings-empty-dark.png", h.tt)
}
