package clientui_test

import (
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// settleDropdown advances past the 100ms menu enter transition so Bounds
// reflect the resting panel geometry rather than an animated offset.
func settleDropdown(tt *ui.Tester) {
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
}

func requireGapDip(t *testing.T, what string, got, want float32) {
	t.Helper()
	if math.Abs(float64(got-want)) > 0.05 {
		t.Errorf("%s = %.3f DIP, want %.3f", what, got, want)
	}
}

// TestSettingsSelectPopupKeepsTwoDipTriggerGap protects the trigger-to-panel
// separation: MyGo's MenuBase attaches with zero offset so the popup's top
// border touches (and during the slide-in overlaps) the trigger's border.
// The shared SettingsSelect must rest 2 DIP below its trigger and, when the
// window flips it above the trigger, 2 DIP above it — and still pick and
// dismiss on click.
func TestSettingsSelectPopupKeepsTwoDipTriggerGap(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// bottomInset pushes the trigger against the window's bottom so
		// MyGo flips the menu above it.
		bottomInset float32
	}{
		{name: "below", bottomInset: 300},
		{name: "flipped above", bottomInset: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			open := false
			picked := ""
			value := "user"
			items := []clientui.SettingsSelectItem{
				{Value: "user", Label: "User"},
				{Value: "project", Label: "repo"},
			}
			tt := ui.NewTester(func(c *ui.Context) {
				ui.Column(c).Fill().Justify(ui.End).Padding(0, 24, tc.bottomInset, 24).Children(func() {
					clientui.SettingsSelect(c, "gap-select", &open, 200, value, items, func(v string) {
						picked = v
					})
				})
			}, 480, 360)
			tt.Frame()

			trigger, ok := tt.AccessByRole(ui.RoleMenuButton, "User")
			if !ok {
				t.Fatal("the select trigger is missing from accessibility")
			}
			open = true
			settleDropdown(tt)

			panel, ok := tt.AccessByRole(ui.RoleMenu, "")
			if !ok {
				t.Fatal("the select popup did not open a menu panel")
			}
			switch tc.name {
			case "below":
				requireGapDip(t, "panel top to trigger bottom",
					panel.Bounds.Y-(trigger.Bounds.Y+trigger.Bounds.H), clientui.DropdownSideOffset)
			case "flipped above":
				if panel.Bounds.Y >= trigger.Bounds.Y {
					t.Fatalf("the menu did not flip above the trigger: panel %v trigger %v", panel.Bounds, trigger.Bounds)
				}
				requireGapDip(t, "panel bottom to trigger top",
					trigger.Bounds.Y-(panel.Bounds.Y+panel.Bounds.H), clientui.DropdownSideOffset)
			}
			requireGapDip(t, "panel left alignment", panel.Bounds.X-trigger.Bounds.X, 0)
			requireGapDip(t, "panel width", panel.Bounds.W, trigger.Bounds.W)

			if err := tt.Click("repo"); err != nil {
				t.Fatalf("the popup item is not clickable: %v", err)
			}
			if picked != "project" {
				t.Errorf("onPick got %q, want %q", picked, "project")
			}
		})
	}
}

// TestSelectBasePopupKeepsTwoDipTriggerGap protects the shared SelectBase
// wiring used by the review scope select (MenuPanel + DropdownPanelGap):
// SelectBase's popover also attaches at AnchorBottomStart/AnchorTopStart with
// no offset and needs the same 2 DIP separation below and above.
func TestSelectBasePopupKeepsTwoDipTriggerGap(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		bottomInset float32
	}{
		{name: "below", bottomInset: 300},
		{name: "flipped above", bottomInset: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			open := false
			choice := "turn"
			tt := ui.NewTester(func(c *ui.Context) {
				ui.Column(c).Fill().Justify(ui.End).Padding(0, 24, tc.bottomInset, 24).Children(func() {
					sel := ui.SelectBaseOpen[string](c, &choice, &open)
					sel.Trigger.Width(160).Height(32).Label("Scope").Children(func() {
						ui.Text(c, choice)
					})
					sel.Popup(func(panel ui.Element) {
						clientui.MenuPanel(c.Theme(), panel)
						clientui.DropdownPanelGap(panel)
						panel.Width(160).Padding(clientui.Space4)
						for _, v := range []string{"turn", "session"} {
							item := sel.Item(v).Height(32).Label(v)
							item.Children(func() { ui.Text(c, v) })
						}
					})
				})
			}, 480, 360)
			tt.Frame()

			trigger, ok := tt.AccessByRole(ui.RolePopUpButton, "Scope")
			if !ok {
				t.Fatal("the SelectBase trigger is missing from accessibility")
			}
			open = true
			settleDropdown(tt)

			panel, ok := tt.AccessByRole(ui.RoleListBox, "")
			if !ok {
				t.Fatal("the SelectBase popup did not open a listbox")
			}
			switch tc.name {
			case "below":
				requireGapDip(t, "listbox top to trigger bottom",
					panel.Bounds.Y-(trigger.Bounds.Y+trigger.Bounds.H), clientui.DropdownSideOffset)
			case "flipped above":
				requireGapDip(t, "listbox bottom to trigger top",
					trigger.Bounds.Y-(panel.Bounds.Y+panel.Bounds.H), clientui.DropdownSideOffset)
			}
		})
	}
}
