package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The MCP page's geometry, against the shared settings constants: the
// toolbar's search ends at the content column's trailing edge, the rows'
// name sits one icon and one gap inside the list row's inset, the switch's
// trailing edge is one row inset inside the content column, and the
// pending row's detail lines align with its name.

// TestSettingsMCPLayoutFollowsTheSharedInsets proves the page's numbers at
// the review widths. The anchors come from the pending project row, whose
// plain row keeps its texts accessible; an editable row's texts fold into
// its button.
func TestSettingsMCPLayoutFollowsTheSharedInsets(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	for _, width := range []int{840, 960} {
		tt.SetSize(width, 1000)
		tt.Frame()

		label := layoutRect(t, tt, ui.RoleText, "MCP")
		search := layoutRect(t, tt, ui.RoleSearch, "Search MCP servers…")
		listTitle := layoutRect(t, tt, ui.RoleText, "Installed")
		newServer := layoutRect(t, tt, ui.RoleButton, "New")
		name := layoutRect(t, tt, ui.RoleText, "context7")
		pending := layoutRect(t, tt, ui.RoleText, "Needs approval")
		switchRect, ok := tt.AccessByRole(ui.RoleSwitch, "Enable context7")
		if !ok {
			t.Fatalf("the context7 switch is missing")
		}

		// The toolbar and the group header share the content column: the
		// search and the create action end at its trailing edge, and the
		// toolbar's label and the list title start at its leading edge.
		requireNear(t, "the search's trailing edge at the content column",
			(search.X+search.W)-(newServer.X+newServer.W), 0)
		requireNear(t, "the toolbar label's leading edge at the content column",
			label.X-listTitle.X, 0)

		// The row's name sits the list row's inset, then the icon block and
		// its gap, inside the card.
		requireNear(t, "the row text's inset", name.X-label.X,
			clientui.SettingsRowInsetX+36+12)

		// The switch ends one row inset inside the content column.
		requireNear(t, "the switch's trailing inset",
			(newServer.X+newServer.W)-(switchRect.Bounds.X+switchRect.Bounds.W),
			clientui.SettingsRowInsetX)

		// The pending row's detail lines align with the name.
		requireNear(t, "the pending lines' alignment with the name",
			pending.X-name.X, 0)
	}
}

// TestSettingsMCPLayoutHoldsAtTwoTimesText proves the page reads at 200%
// text: the toolbar and the rows stay inside the window.
func TestSettingsMCPLayoutHoldsAtTwoTimesText(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	tt.SetSize(840, 1000)
	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	for _, label := range []string{"New", "context7", "Enable"} {
		role := ui.RoleText
		if label != "context7" {
			role = ui.RoleButton
		}
		rect := layoutRect(t, tt, role, label)
		if rect.X < 0 || rect.X+rect.W > 840 || rect.Y < 0 {
			t.Errorf("the %q control left the window at 200%% text: %+v", label, rect)
		}
	}
}
