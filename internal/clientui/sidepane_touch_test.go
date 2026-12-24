package clientui

import (
	"math"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// TestPaneStripTouchKeeps28VisualsInside44HitBoxes locks the touch contract:
// every interactive outer box is >=44x44 with no sibling overlap, while the
// painted tab pill stays 28 tall centered inside its 44 box and the close
// icon paints at its desktop offset (tab outer right - 15).
func TestPaneStripTouchKeeps28VisualsInside44HitBoxes(t *testing.T) {
	t.Parallel()
	light := LightTheme()
	stripW := float32(408) // viewport 408-44-56 = 308 -> 3 tabs at (308-44-12)/3 = 84
	closedIdx, activatedIdx := -1, -1
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(light)
		ui.Column(c).Fill().Background(light.Background).Children(func() {
			PaneStrip(c, stripW, []PaneTab{
				{Key: "a", Icon: icons.FolderOpen, Title: "Files"},
				{Key: "b", Icon: icons.FileDiff, Title: "Review"},
				{Key: "c", Icon: icons.Bot, Title: "Beta"},
			}, 1, PaneStripOptions{
				Density:    DensityComfortable,
				OnActivate: func(i int) { activatedIdx = i },
				OnClose:    func(i int) { closedIdx = i },
				OnAdd:      func() {},
				Toggle:     &PaneToggle{Icon: icons.PanelRight, Label: "Toggle side pane"},
				Overview:   &PaneOverviewOptions{},
			})
		})
	}, int(stripW), 120)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	ov, ok := tt.Access("Search tabs")
	if !ok {
		t.Fatalf("overview trigger missing")
	}
	add, ok := tt.Access("New tab")
	if !ok {
		t.Fatalf("inline add missing")
	}
	tog, ok := tt.Access("Toggle side pane")
	if !ok {
		t.Fatalf("toggle missing")
	}
	t0, _ := tt.Access("Files")
	t1, _ := tt.Access("Review")
	t2, _ := tt.Access("Beta")

	// Outer touch boxes and slot positions, exact to half a DIP.
	if !paneNear(ov.Bounds.X, 0, 0.5) || !paneNear(ov.Bounds.W, 44, 0.5) || !paneNear(ov.Bounds.H, 44, 0.5) {
		t.Errorf("overview outer box = %+v, want X=0 W=44 H=44", ov.Bounds)
	}
	if !paneNear(t0.Bounds.X, 44, 0.5) || !paneNear(t0.Bounds.W, 84, 0.5) || !paneNear(t0.Bounds.H, 44, 0.5) {
		t.Errorf("tab 0 outer box = %+v, want X=44 W=84 H=44", t0.Bounds)
	}
	if !paneNear(t1.Bounds.X, 132, 0.5) || !paneNear(t2.Bounds.X, 220, 0.5) {
		t.Errorf("tab 1/2 X = %v/%v, want 132/220", t1.Bounds.X, t2.Bounds.X)
	}
	if !paneNear(add.Bounds.X, 308, 0.5) || !paneNear(add.Bounds.W, 44, 0.5) {
		t.Errorf("inline add box = %+v, want X=308 W=44", add.Bounds)
	}
	if !paneNear(tog.Bounds.X, 356, 0.5) || !paneNear(tog.Bounds.W, 44, 0.5) || !paneNear(tog.Bounds.H, 44, 0.5) {
		t.Errorf("toggle box = %+v, want X=356 W=44 H=44", tog.Bounds)
	}

	// Painted pill height check on the active tab: pixels 5px inside the
	// 44 outer box top (outerY+3) and 4px from its bottom (outerY+40) sit
	// OUTSIDE the 28 visual pill (which spans outerY+8 .. outerY+36), so
	// they must show the page background; outerY+10 is inside the pill.
	img := tt.Image()
	midX := int(t1.Bounds.X + 76) // left of the X glyph, right of clipped text
	panePixelNear(t, img, midX, int(t1.Bounds.Y+3), light.Background, 1)
	panePixelNear(t, img, midX, int(t1.Bounds.Y+40), light.Background, 1)
	wantSelected := paneSelectedFill(light).Over(light.Background)
	panePixelNear(t, img, int(t1.Bounds.X+12), int(t1.Bounds.Y+10), wantSelected, 2)

	// Close hit box: 44x44, right-anchored and fully contained inside its
	// own tab so it cannot steal touches from a neighboring tab.
	closeR, ok := tt.Find("Close Review")
	if !ok {
		t.Fatalf("active close missing: %q", tt.Texts())
	}
	if !paneNear(closeR.W, 44, 0.01) || !paneNear(closeR.H, 44, 0.01) {
		t.Errorf("touch close hit box = %+v, want 44x44", closeR)
	}
	if closeR.X < t1.Bounds.X-0.5 || closeR.X+closeR.W > t1.Bounds.X+t1.Bounds.W+0.5 {
		t.Errorf("close hit box %+v escapes tab bounds %+v", closeR, t1.Bounds)
	}

	// Measure the painted X glyph's horizontal center via its ink centroid
	// and compare with the desktop icon center offset (tab right - 15).
	wantCX := t1.Bounds.X + t1.Bounds.W - 15
	wantCY := t1.Bounds.Y + 22 // pill center
	sumX, count := float64(0), 0
	for y := int(wantCY) - 8; y <= int(wantCY)+8; y++ {
		for x := int(wantCX) - 10; x <= int(wantCX)+10; x++ {
			r, _, _, _ := img.At(x, y).RGBA()
			if r>>8 < uint32(wantSelected.R)-30 {
				sumX += float64(x)
				count++
			}
		}
	}
	if count == 0 {
		t.Fatalf("no close glyph pixels found around expected center (%.1f, %.1f)", wantCX, wantCY)
	}
	meanX := sumX / float64(count)
	if math.Abs(meanX-float64(wantCX)) > 1.5 {
		t.Errorf("close glyph mean X = %.2f, want %.2f (tab right - 15)", meanX, wantCX)
	}

	// Clicking the close hit box closes only, never activates.
	tt.ClickAt(closeR.X+closeR.W/2, closeR.Y+closeR.H/2)
	tt.Frame()
	if closedIdx != 1 || activatedIdx != -1 {
		t.Errorf("touch close click: closed=%d activated=%d, want closed=1 activated=-1", closedIdx, activatedIdx)
	}

	// Every button on the strip meets the 44 side floor and avoids partial
	// overlap (mirrors audit rules on the interactive tree).
	buttons := make([]ui.Rect, 0)
	for _, info := range tt.AccessAll() {
		if info.Role != ui.RoleButton || info.Bounds.W <= 0 {
			continue
		}
		if info.Bounds.W+0.5 < 44 || info.Bounds.H+0.5 < 44 {
			t.Errorf("button %q below 44 floor: %+v", info.Name, info.Bounds)
		}
		buttons = append(buttons, info.Bounds)
	}
	for i := 0; i < len(buttons); i++ {
		for j := i + 1; j < len(buttons); j++ {
			a, b := buttons[i], buttons[j]
			ix := min(a.X+a.W, b.X+b.W) - max(a.X, b.X)
			iy := min(a.Y+a.H, b.Y+b.H) - max(a.Y, b.Y)
			if ix <= 0 || iy <= 0 {
				continue
			}
			contained := (a.X <= b.X && a.Y <= b.Y && a.X+a.W >= b.X+b.W && a.Y+a.H >= b.Y+b.H) ||
				(b.X <= a.X && b.Y <= a.Y && b.X+b.W >= a.X+a.W && b.Y+b.H >= a.Y+a.H)
			if !contained {
				t.Errorf("buttons overlap without containment: %+v and %+v", a, b)
			}
		}
	}
}
