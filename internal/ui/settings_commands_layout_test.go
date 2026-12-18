package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The Commands page's geometry, against the shared settings constants: the
// header row shares one edge with the group's actions, the rows keep the list
// card's inset, and the icon tile leads the text the reference's gap apart.

// TestSettingsCommandsLayoutFollowsTheSharedInsets proves the page's numbers:
// the new action and the rows' switches share the content column's trailing
// edge, the row text sits one icon tile and one list-row inset inside the
// card, and the header's count shares the action row's center line.
func TestSettingsCommandsLayoutFollowsTheSharedInsets(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openCommandsSettings(t, h)
	for _, width := range []int{840, 960} {
		tt.SetSize(width, 1000)
		tt.Frame()

		// The header row's select, count, and search share one center line;
		// the group header's title and its actions share another, and the new
		// action's trailing edge is the content column's trailing edge, the
		// rows' switches one list-row inset inside it.
		count := layoutRect(t, tt, ui.RoleText, "3 commands")
		scopeTrigger := layoutRect(t, tt, ui.RoleMenuButton, "User")
		search, ok := tt.AccessByRole(ui.RoleSearch, "Search commands...")
		if !ok {
			t.Fatalf("the search field is missing")
		}
		create := layoutRect(t, tt, ui.RoleButton, "New")
		title := layoutRect(t, tt, ui.RoleText, "Installed")
		requireNear(t, "the header row's shared center line",
			count.Y+count.H/2, scopeTrigger.Y+scopeTrigger.H/2)
		requireNear(t, "the header row's shared center line",
			count.Y+count.H/2, search.Bounds.Y+search.Bounds.H/2)
		requireNear(t, "the group header's shared center line",
			title.Y+title.H/2, create.Y+create.H/2)
		switchRect, ok := tt.AccessByRole(ui.RoleSwitch, "Enabled")
		if !ok {
			t.Fatalf("the review switch is missing")
		}
		requireNear(t, "the row controls' trailing inset",
			(create.X+create.W)-(switchRect.Bounds.X+switchRect.Bounds.W), clientui.SettingsRowInsetX)

		// The group title starts at the column's edge; the row's clickable
		// block — the icon tile's neighbor — sits one list-row inset plus one
		// icon tile and its gap inside the card.
		row := layoutRect(t, tt, ui.RoleButton, "/review [scope] Review the working tree")
		requireNear(t, "the row block's inset behind the icon tile",
			row.X-title.X, clientui.SettingsRowInsetX+36+clientui.Space12)
	}
}

// TestSettingsCommandsLayoutHoldsAtTwoTimesText proves the page reads at
// 200% text: the header and the rows stay inside the window.
func TestSettingsCommandsLayoutHoldsAtTwoTimesText(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openCommandsSettings(t, h)
	tt.SetSize(840, 1000)
	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	for _, label := range []string{"New", "Refresh", "/review [scope] Review the working tree"} {
		rect := layoutRect(t, tt, ui.RoleButton, label)
		if rect.X < 0 || rect.X+rect.W > 840 || rect.Y < 0 {
			t.Errorf("the %q control left the window at 200%% text: %+v", label, rect)
		}
	}
}
