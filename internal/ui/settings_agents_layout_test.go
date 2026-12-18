package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The Agents page's geometry, against the shared settings constants: the
// header row shares one edge with the cards' rows, the rows keep the list
// card's inset, and the controls sit at the trailing edge.

// TestSettingsAgentsLayoutFollowsTheSharedInsets proves the page's numbers:
// the new-agent action and the rows' actions share the content column's
// trailing edge, the row text sits the list row's inset inside the card, and
// the header's count shares the action row's center line.
func TestSettingsAgentsLayoutFollowsTheSharedInsets(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsSettings(t, h)
	for _, width := range []int{840, 960} {
		tt.SetSize(width, 1000)
		tt.Frame()

		// The count and the new action share the header row's center line;
		// the new action's trailing edge is the content column's trailing
		// edge, and the rows' last control lands one list-row inset inside
		// it.
		count := layoutRect(t, tt, ui.RoleText, "5 agents")
		create := layoutRect(t, tt, ui.RoleButton, "New agent")
		deleteAction := layoutRect(t, tt, ui.RoleButton, "Delete")
		requireNear(t, "the header row's shared center line",
			count.Y+count.H/2, create.Y+create.H/2)
		requireNear(t, "the row actions' trailing inset",
			(create.X+create.W)-(deleteAction.X+deleteAction.W), clientui.SettingsRowInsetX)

		// The reviewer row's name sits one list-row inset inside the card,
		// against the count text that starts at the column's edge.
		name := layoutRect(t, tt, ui.RoleText, "reviewer")
		requireNear(t, "the row text's inset", name.X-count.X, clientui.SettingsRowInsetX)

		// The edit action sits between the switch and the delete, one gap
		// apart.
		edit := layoutRect(t, tt, ui.RoleButton, "Edit")
		switchRect, ok := tt.AccessByRole(ui.RoleSwitch, "Enabled")
		if !ok {
			t.Fatalf("the reviewer switch is missing")
		}
		requireNear(t, "the gap between the edit and delete actions",
			deleteAction.X-(edit.X+edit.W), clientui.Space8)
		requireNear(t, "the gap between the switch and the edit action",
			edit.X-(switchRect.Bounds.X+switchRect.Bounds.W), clientui.Space8)
	}
}

// TestSettingsAgentsLayoutHoldsAtTwoTimesText proves the page reads at 200%
// text: the header and the rows stay inside the window.
func TestSettingsAgentsLayoutHoldsAtTwoTimesText(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsSettings(t, h)
	tt.SetSize(840, 1000)
	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	for _, label := range []string{"New agent", "Edit", "Delete", "reviewer"} {
		role := ui.RoleButton
		if label == "reviewer" {
			role = ui.RoleText
		}
		rect := layoutRect(t, tt, role, label)
		if rect.X < 0 || rect.X+rect.W > 840 || rect.Y < 0 {
			t.Errorf("the %q control left the window at 200%% text: %+v", label, rect)
		}
	}
}
