package clientui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// TestPaneStripTouchNarrowTabCenterActivatesNotCloses protects against the
// real-device regression seen on Android: a 44-wide close hit box inside a
// 75-DIP (or 60-DIP floor) tab starts left of the tab's center and closed
// the tab when tapping its middle. With a 28-wide right-anchored close hit
// box, tapping the tab center/icon side activates, and tapping only the
// right close icon closes.
func TestPaneStripTouchNarrowTabCenterActivatesNotCloses(t *testing.T) {
	closedIdx, activatedIdx := -1, -1
	// Shrink 4 tabs to 76-DIP pills (like the 75-DIP pills seen on Android)
	// WITHOUT overflowing the viewport (464 - 44 left - 56 right = 364 =
	// 4*76 + 4*4 gaps + 44 inline add), so no tab is clipped or auto-scrolled.
	stripW := float32(464)
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(LightTheme())
		PaneStrip(c, stripW, []PaneTab{
			{Key: "a", Icon: icons.FolderOpen, Title: "Files"},
			{Key: "b", Icon: icons.FileDiff, Title: "Review"},
			{Key: "c", Icon: icons.Bot, Title: "Subagent"},
			{Key: "d", Icon: icons.File, Title: "Notes"},
		}, 0, PaneStripOptions{
			Density:    DensityComfortable,
			OnActivate: func(i int) { activatedIdx = i },
			OnClose:    func(i int) { closedIdx = i },
			OnAdd:      func() {},
			Toggle:     &PaneToggle{Icon: icons.PanelRight, Label: "Toggle side pane"},
			Overview:   &PaneOverviewOptions{},
		})
	}, int(stripW), 120)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	tab, ok := tt.Access("Review") // inactive tab at index 1
	if !ok {
		t.Fatalf("inactive tab missing")
	}
	if tab.Bounds.W > 80 {
		t.Fatalf("expected narrow floored tab (<=80 DIP), got %+v", tab.Bounds)
	}
	// Tap the center of the inactive tab: must activate it, never close it.
	tt.ClickAt(tab.Bounds.X+tab.Bounds.W/2, tab.Bounds.Y+tab.Bounds.H/2)
	tt.Frame()
	if activatedIdx != 1 || closedIdx != -1 {
		t.Fatalf("tap at narrow tab center: activated=%d closed=%d, want activated=1 closed=-1",
			activatedIdx, closedIdx)
	}

	// Now tab 1 is active (close icon shown); tapping its icon center
	// (tab right - 15, vertical center) closes it without activating.
	activatedIdx = -1
	activeTab, _ := tt.Access("Review")
	iconX := activeTab.Bounds.X + activeTab.Bounds.W - 15
	iconY := activeTab.Bounds.Y + activeTab.Bounds.H/2
	tt.ClickAt(iconX, iconY)
	tt.Frame()
	if closedIdx != 1 || activatedIdx != -1 {
		t.Errorf("tap on close icon center: closed=%d activated=%d, want closed=1 activated=-1", closedIdx, activatedIdx)
	}
}
