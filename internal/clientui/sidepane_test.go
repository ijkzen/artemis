package clientui

import (
	"image"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

func paneNear(got, want, tol float32) bool {
	d := got - want
	if d < 0 {
		d = -d
	}
	return d <= tol
}

func panePixelNear(t *testing.T, img *image.RGBA, x, y int, want ui.Color, tol uint8) {
	t.Helper()
	r, g, b, _ := img.At(x, y).RGBA()
	gotR, gotG, gotB := uint8(r>>8), uint8(g>>8), uint8(b>>8)
	diff := func(a, b uint8) uint8 {
		if a > b {
			return a - b
		}
		return b - a
	}
	if diff(gotR, want.R) > tol || diff(gotG, want.G) > tol || diff(gotB, want.B) > tol {
		t.Errorf("pixel (%d,%d) = (%d,%d,%d), want (%d,%d,%d) ±%d",
			x, y, gotR, gotG, gotB, want.R, want.G, want.B, tol)
	}
}

func paneRoleNamedInside(tt *ui.Tester, name string, minX, minY, maxX float32) (ui.AccessInfo, bool) {
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && info.Name == name &&
			info.Bounds.X >= minX && info.Bounds.X < maxX &&
			info.Bounds.Y >= minY && info.Bounds.W > 0 {
			return info, true
		}
	}
	return ui.AccessInfo{}, false
}

// TestPaneTabLayoutMatchesFlexBasisShrinkAndFloor protects the reference's
// flex-[1_1_9.75rem] min-w-15 max-w-39 width rule: tabs cap at 156 on wide
// strips, shrink equally below 156 while the inline "+" holds 28, and floor
// at 60 with horizontal overflow once even the floors cannot fit.
func TestPaneTabLayoutMatchesFlexBasisShrinkAndFloor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		viewportW        float32
		n                int
		pinned, hasAdd   bool
		wantTab, wantBox float32
	}{
		{"capped at 156 with inline plus", 380, 2, false, true, 156, 380},
		{"fair share below cap", 240, 2, false, true, 102, 240},           // (240-28-8)/2
		{"three tabs four gaps", 244, 3, false, true, 68, 244},            // (244-28-12)/3
		{"60 floor spills horizontally", 128, 5, true, true, 60, 316},     // 5*60 + 4*4 = 316
		{"pinned fair share above floor", 200, 3, true, true, 64, 200},    // (200-8)/3
		{"no add button widens fair share", 200, 2, true, false, 98, 200}, // (200-4)/2
		{"empty strip", 200, 0, false, true, 0, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tabW, boxW := paneTabLayout(tc.viewportW, tc.n, tc.pinned, tc.hasAdd, PaneActionSize)
			if !paneNear(tabW, tc.wantTab, 0.01) || !paneNear(boxW, tc.wantBox, 0.01) {
				t.Errorf("paneTabLayout(%v, %d, %v, %v) = (%v, %v), want (%v, %v)",
					tc.viewportW, tc.n, tc.pinned, tc.hasAdd, tabW, boxW, tc.wantTab, tc.wantBox)
			}
		})
	}
}

// TestResolvePaneTabsOverflowHysteresisAndTolerance protects ZCode's
// sidePaneLayout.ts formula, including the Schmitt band that keeps the "+"
// from flapping as moving it to the right group shrinks the viewport.
func TestResolvePaneTabsOverflowHysteresisAndTolerance(t *testing.T) {
	t.Parallel()
	// n=4 minimum content with inline "+" is 4*60 + 3*4 + 4 + 28 = 284.
	for _, tc := range []struct {
		name      string
		addInside bool
		n         int
		viewportW float32
		addW      float32
		want      bool
	}{
		{"inline at tolerance boundary stays inline", true, 4, 283, 28, false},
		{"inline below tolerance pins", true, 4, 282.9, 28, true},
		{"pinned stays pinned below release threshold", false, 4, 250, 28, true},
		{"pinned holds just inside release threshold", false, 4, 254.9, 28, true},
		{"pinned releases at its own threshold", false, 4, 255, 28, false},
		{"zero tabs do not overflow normal width", true, 0, 100, 28, false},
		{"zero tabs still pin lone plus in tiny viewport", true, 0, 26, 28, true},
		{"no add button never pins", true, 10, 10, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolvePaneTabsOverflow(tc.addInside, tc.n, tc.viewportW, tc.addW); got != tc.want {
				t.Errorf("resolvePaneTabsOverflow(%v, %d, %v, %v) = %v, want %v",
					tc.addInside, tc.n, tc.viewportW, tc.addW, got, tc.want)
			}
		})
	}

	// Schmitt band on strip width W (40 left slot, 40 inline right group vs
	// 72 pinned right group): for n=4, inline pins below W=363 while pinned
	// stays pinned below W=367. At W=365 the two states hold their own value.
	vpUnpinned := float32(365 - 40 - 40)
	vpPinned := float32(365 - 40 - 72)
	if resolvePaneTabsOverflow(true, 4, vpUnpinned, 28) {
		t.Errorf("at W=365 previously-inline strip should stay inline")
	}
	if !resolvePaneTabsOverflow(false, 4, vpPinned, 28) {
		t.Errorf("at W=365 previously-pinned strip should stay pinned")
	}
}

// TestFilterPaneOverviewItemsScoresAndMatchesAllTokens protects the ported
// sidePaneTabSearch.ts rules: whitespace-separated tokens AND together over
// title+hint+type combined, scored start-of-title 120, word prefix 90,
// title substring 70, hint 40, type 20, other-field 1, stably sorted.
func TestFilterPaneOverviewItemsScoresAndMatchesAllTokens(t *testing.T) {
	t.Parallel()
	items := []PaneOverviewItem{
		{Key: "start", Title: "Notes final", Hint: "docs/a.md"},    // 120 (title starts with notes)
		{Key: "word", Title: "The notes", Hint: "notes"},           // 90 (word prefix in title)
		{Key: "exact", Title: "notes", Hint: "elsewhere"},          // 120, ties with start -> stable
		{Key: "type", Title: "Terminal", TypeLabel: "Shell notes"}, // 20 (type label only)
		{Key: "miss", Title: "Review", Hint: "src/main.go"},        // filtered out
		{Key: "both", Title: "main.go notes", Hint: "notes"},       // has both multi tokens
	}
	got := filterPaneOverviewItems(items[:5], "  NOTES ")
	wantOrder := []string{"start", "exact", "word", "type"}
	keys := make([]string, 0, len(got))
	for _, item := range got {
		keys = append(keys, item.Key)
	}
	if !slices.Equal(keys, wantOrder) {
		t.Errorf("ranked keys = %v, want %v", keys, wantOrder)
	}
	// Multi-token AND: each part must match on the SAME item.
	multi := filterPaneOverviewItems(items, "notes main.go")
	if len(multi) != 1 || multi[0].Key != "both" {
		t.Errorf("multi-token query matched wrong rows: %+v", multi)
	}
	if len(filterPaneOverviewItems(items, "zzz")) != 0 {
		t.Errorf("non-matching query returned rows")
	}
	if all := filterPaneOverviewItems(items, "  "); len(all) != len(items) {
		t.Errorf("whitespace-only query dropped rows: %d", len(all))
	}
}

// TestPaneStripRendersReferenceGeometryAndLeftAlignedContent measures the
// rendered strip: 48 band, 40 left overview slot, 156 tabs starting after
// the slot, inline "+", toggle 8 inside the right inner border, 20x20 close
// at right inset 5, icon+title left aligned (not ButtonBase's center), and
// the Zai selected fill rather than SurfacePressed.
func TestPaneStripRendersReferenceGeometryAndLeftAlignedContent(t *testing.T) {
	t.Parallel()
	stripW := float32(460)
	var lightTheme *ui.Theme
	tt := ui.NewTester(func(c *ui.Context) {
		th := ThemeFor(false)
		c.SetTheme(th)
		lightTheme = th
		ui.Column(c).Fill().Background(th.Background).Children(func() {
			PaneStrip(c, stripW, []PaneTab{
				{Key: "files", Icon: icons.FolderOpen, Title: "Files"},
				{Key: "review", Icon: icons.FileDiff, Title: "Review"},
			}, 1, PaneStripOptions{
				OnActivate: func(int) {},
				OnClose:    func(int) {},
				OnAdd:      func() {},
				Toggle:     &PaneToggle{Icon: icons.PanelRight, Label: "Toggle side pane"},
				Overview:   &PaneOverviewOptions{},
			})
		})
	}, int(stripW), 120)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	files, ok := tt.Access("Files")
	if !ok {
		t.Fatalf("Files tab missing: %q", tt.Texts())
	}
	review, ok := tt.Access("Review")
	if !ok {
		t.Fatalf("Review tab missing")
	}
	ov, ok := tt.Access("Search tabs")
	if !ok {
		t.Fatalf("overview trigger missing: %q", tt.Texts())
	}
	add, ok := tt.Access("New tab")
	if !ok {
		t.Fatalf("inline + missing")
	}
	tog, ok := tt.Access("Toggle side pane")
	if !ok {
		t.Fatalf("toggle missing")
	}
	if !paneNear(files.Bounds.X, PaneOverviewSlotWidth, 0.5) {
		t.Errorf("first tab X = %v, want %v", files.Bounds.X, PaneOverviewSlotWidth)
	}
	if !paneNear(ov.Bounds.X, 8, 0.5) || !paneNear(ov.Bounds.W, 28, 0.5) {
		t.Errorf("overview button = %+v, want X=8 W=28", ov.Bounds)
	}
	if !paneNear(files.Bounds.W, 156, 0.01) || !paneNear(review.Bounds.W, 156, 0.01) {
		t.Errorf("wide-strip tab widths = %v, %v, want 156", files.Bounds.W, review.Bounds.W)
	}
	if !paneNear(review.Bounds.X-(files.Bounds.X+files.Bounds.W), 4, 0.5) {
		t.Errorf("tab gap = %v, want 4", review.Bounds.X-(files.Bounds.X+files.Bounds.W))
	}
	if !paneNear(add.Bounds.X-(review.Bounds.X+review.Bounds.W), 4, 0.5) {
		t.Errorf("inline + offset = %v, want 4 after last tab", add.Bounds.X-(review.Bounds.X+review.Bounds.W))
	}
	if !paneNear(stripW-(tog.Bounds.X+tog.Bounds.W), 8, 0.5) {
		t.Errorf("toggle right inset = %v, want 8", stripW-(tog.Bounds.X+tog.Bounds.W))
	}
	if !paneNear(ov.Bounds.Y, files.Bounds.Y, 0.5) || !paneNear(ov.Bounds.H, 28, 0.5) {
		t.Errorf("overview Y/H = %v/%v, want aligned with tab Y %v H 28", ov.Bounds.Y, ov.Bounds.H, files.Bounds.Y)
	}

	closeR, hasClose := tt.Find("Close Review")
	if !hasClose || !paneNear(closeR.W, 20, 0.01) || !paneNear(closeR.H, 20, 0.01) {
		t.Fatalf("active close box = %+v (found %v), want 20x20", closeR, hasClose)
	}
	if !paneNear((review.Bounds.X+review.Bounds.W)-(closeR.X+closeR.W), 5, 0.5) {
		t.Errorf("close outer right inset = %v, want 5",
			(review.Bounds.X+review.Bounds.W)-(closeR.X+closeR.W))
	}
	if !paneNear(closeR.Y, review.Bounds.Y+4, 0.5) {
		t.Errorf("close Y = %v, want tab Y + 4 = %v", closeR.Y, review.Bounds.Y+4)
	}

	// Pixel checks: page background, selected fill, and left-aligned icon ink.
	pageBG := lightTheme.Background
	img := tt.Image()
	panePixelNear(t, img, int(files.Bounds.X+files.Bounds.W-40), int(files.Bounds.Y+files.Bounds.H/2), pageBG, 1)
	wantSelected := paneSelectedFill(lightTheme).Over(pageBG)
	panePixelNear(t, img, int(review.Bounds.X+review.Bounds.W-40), int(review.Bounds.Y+review.Bounds.H/2), wantSelected, 2)
	// The open pane's trailing toggle keeps !bg-selected even without hover
	// (WorkspaceSidePaneToggleButton.tsx:50); sample 2px inside its left edge
	// at mid-height, outside the centered 16px glyph box (which starts at +6).
	panePixelNear(t, img, int(tog.Bounds.X)+2, int(tog.Bounds.Y+tog.Bounds.H/2), wantSelected, 2)

	// Dark Zai selected fill is 10% white (alpha ~26), distinct from 14%.
	darkSelected := paneSelectedFill(DarkTheme())
	if darkSelected.A < 25 || darkSelected.A > 26 {
		t.Errorf("dark paneSelectedFill alpha = %d, want ~26 (10%%)", darkSelected.A)
	}

	y := int(files.Bounds.Y + files.Bounds.H/2)
	firstInk := -1
	for x := int(files.Bounds.X) + 2; x < int(files.Bounds.X)+60; x++ {
		r, g, b, _ := img.At(x, y).RGBA()
		if r>>8 != uint32(pageBG.R) || g>>8 != uint32(pageBG.G) || b>>8 != uint32(pageBG.B) {
			firstInk = x
			break
		}
	}
	if firstInk < int(files.Bounds.X)+6 || firstInk > int(files.Bounds.X)+16 {
		t.Errorf("first tab ink at X=%d relative to tab X=%v (offset %d), want left-aligned offset 6..16",
			firstInk, files.Bounds.X, firstInk-int(files.Bounds.X))
	}
}

// TestPaneStripInactiveHoverShowsCloseWithHoverFill protects the reference
// hover branch: inactive hover uses --color-hover (5%), reveals the close
// button, keeps it visible while the pointer is on the close itself, and
// clicking close never activates the parent tab.
func TestPaneStripInactiveHoverShowsCloseWithHoverFill(t *testing.T) {
	closedIdx, activatedIdx := -1, -1
	stripW := float32(340)
	lightTheme := LightTheme()
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(lightTheme)
		ui.Column(c).Fill().Background(lightTheme.Background).Children(func() {
			PaneStrip(c, stripW, []PaneTab{
				{Key: "a", Icon: icons.FolderOpen, Title: "Alpha"},
				{Key: "b", Icon: icons.FileDiff, Title: "Beta"},
			}, 1, PaneStripOptions{
				OnActivate: func(i int) { activatedIdx = i },
				OnClose:    func(i int) { closedIdx = i },
				Toggle:     &PaneToggle{Icon: icons.PanelRight, Label: "Toggle side pane"},
				Overview:   &PaneOverviewOptions{},
			})
		})
	}, int(stripW), 120)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	tab, ok := tt.Access("Alpha")
	if !ok {
		t.Fatalf("Alpha tab missing")
	}
	tt.Move(tab.Bounds.X+45, tab.Bounds.Y+tab.Bounds.H/2)
	tt.Frame()
	closeR, ok := tt.Find("Close Alpha")
	if !ok {
		t.Fatalf("hovered inactive tab did not reveal close: %q", tt.Texts())
	}
	if closeR.W != 20 || closeR.H != 20 {
		t.Errorf("hover close box = %+v, want 20x20", closeR)
	}
	// Tab width: (340 - 80 - 36)/2 = 112. Sample a clear spot left of close.
	panePixelNear(t, tt.Image(), int(tab.Bounds.X+80), int(tab.Bounds.Y+tab.Bounds.H/2),
		HoverFill(lightTheme).Over(lightTheme.Background), 2)

	tt.Move(closeR.X+closeR.W/2, closeR.Y+closeR.H/2)
	tt.Frame()
	still, ok := tt.Find("Close Alpha")
	if !ok {
		t.Fatalf("close vanished while hovering it (group hover broken)")
	}
	tt.ClickAt(still.X+still.W/2, still.Y+still.H/2)
	tt.Frame()
	if closedIdx != 0 {
		t.Errorf("close callback index = %d, want 0", closedIdx)
	}
	if activatedIdx != -1 {
		t.Errorf("clicking close also activated tab %d", activatedIdx)
	}
}

// TestPaneStripPinsPlusOnOverflowAndScrollsHorizontally proves the strip's
// narrow-width behavior end to end: shrink below 156, pin "+" into the right
// group only past the minimums, floor every tab at 60, scroll sideways, and
// hold the hysteresis band before releasing back to inline.
func TestPaneStripPinsPlusOnOverflowAndScrollsHorizontally(t *testing.T) {
	tabs := []PaneTab{
		{Key: "k0", Icon: icons.FolderOpen, Title: "Tab 0"},
		{Key: "k1", Icon: icons.FolderOpen, Title: "Tab 1"},
		{Key: "k2", Icon: icons.FolderOpen, Title: "Tab 2"},
		{Key: "k3", Icon: icons.FolderOpen, Title: "Tab 3"},
		{Key: "k4", Icon: icons.FolderOpen, Title: "Tab 4"},
	}
	stripW := float32(460)
	pinned := false
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(LightTheme())
		PaneStrip(c, stripW, tabs, 0, PaneStripOptions{
			OnActivate: func(int) {},
			OnClose:    func(int) {},
			OnAdd:      func() {},
			PlusPinned: &pinned,
			Toggle:     &PaneToggle{Icon: icons.PanelRight, Label: "Toggle side pane"},
			Overview:   &PaneOverviewOptions{},
		})
	}, 460, 120)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	if pinned {
		t.Fatalf("5 tabs pinned already at width 460 (min content 348 vs viewport 380)")
	}
	t0, _ := tt.Access("Tab 0")
	// Fair share: (380 - 28 - 5*4)/5 = 66.4.
	if !paneNear(t0.Bounds.W, 66.4, 0.6) {
		t.Errorf("unpinned 5-tab width at 460 = %v, want ~66.4", t0.Bounds.W)
	}

	// Narrow to 240: "+" pins into the right group, tabs floor at 60.
	stripW = 240
	tt.SetSize(240, 120)
	tt.Frame()
	if !pinned {
		t.Fatalf("5 tabs at width 240 did not pin the + button")
	}
	t0, _ = tt.Access("Tab 0")
	t1, _ := tt.Access("Tab 1")
	if !paneNear(t0.Bounds.W, 60, 0.01) || !paneNear(t1.Bounds.W, 60, 0.01) {
		t.Errorf("floored tab widths = %v, %v, want 60", t0.Bounds.W, t1.Bounds.W)
	}
	if !paneNear(t0.Bounds.X, 40, 0.5) || !paneNear(t1.Bounds.X, 104, 0.5) {
		t.Errorf("floored tab positions X0=%v X1=%v, want 40 and 104", t0.Bounds.X, t1.Bounds.X)
	}
	add, ok := tt.Access("New tab")
	if !ok {
		t.Fatalf("pinned + missing")
	}
	tog, _ := tt.Access("Toggle side pane")
	// Toggle right at 240-8=232 (X 204); pinned + sits 4 left of it (X 172).
	if !paneNear(add.Bounds.X, 172, 0.6) || !paneNear(tog.Bounds.X, 204, 0.6) {
		t.Errorf("pinned + / toggle X = %v / %v, want 172 / 204", add.Bounds.X, tog.Bounds.X)
	}

	// Horizontal scroll moves the floored tabs inside the viewport. Tab 1
	// (X 104..164) is fully inside the 40..168 viewport before and after a
	// 30-DIP scroll (so neither its X nor W is clipped in AccessInfo).
	t1Before, ok := tt.Access("Tab 1")
	if !ok || t1Before.Bounds.W != 60 {
		t.Fatalf("Tab 1 not visible before scroll: %+v", t1Before.Bounds)
	}
	tt.Scroll(100, 20, 30, 0)
	tt.Frame()
	t1After, _ := tt.Access("Tab 1")
	if !paneNear(t1Before.Bounds.X-t1After.Bounds.X, 30, 2) {
		t.Errorf("horizontal scroll by 30 moved Tab 1 by %v (before X %v, after X %v)",
			t1Before.Bounds.X-t1After.Bounds.X, t1Before.Bounds.X, t1After.Bounds.X)
	}
	// And the previously clipped Tab 2 enters the viewport.
	t2After, ok := tt.Access("Tab 2")
	if !ok || t2After.Bounds.W == 0 {
		t.Errorf("scrolling 30 DIP did not bring the clipped third tab into view: %+v", t2After.Bounds)
	}

	// Hysteresis band for n=5 is strip width [427, 431): stays pinned at 428,
	// releases to inline at 432.
	stripW = 428
	tt.SetSize(428, 120)
	tt.Frame()
	if !pinned {
		t.Errorf("resizing into hysteresis band (428) unpinned + prematurely")
	}
	stripW = 432
	tt.SetSize(432, 120)
	tt.Frame()
	if pinned {
		t.Errorf("width 432 above release threshold stayed pinned")
	}
	t4, _ := tt.Access("Tab 4")
	add, _ = tt.Access("New tab")
	if !paneNear(add.Bounds.X-(t4.Bounds.X+t4.Bounds.W), 4, 1) {
		t.Errorf("after unpinning, + offset from last tab = %v, want inline 4",
			add.Bounds.X-(t4.Bounds.X+t4.Bounds.W))
	}
}

// TestPaneOverviewPopupStatesAndInteractions drives the overview popover
// through open/focus, measured slot geometry, close-without-dismiss,
// search/no-results branches, Escape clearing query, row activation and
// recent-tab reopen.
func TestPaneOverviewPopupStatesAndInteractions(t *testing.T) {
	open := false
	query := ""
	focus := false
	var closedKeys, activatedKeys, reopenedKeys []string
	tabs := []PaneOverviewItem{
		{Key: "files", Icon: icons.FolderOpen, Title: "Files", TimeLabel: "just now"},
		{Key: "review", Icon: icons.FileDiff, Title: "Review", TimeLabel: "2m", Active: true},
	}
	recent := []PaneOverviewItem{
		{Key: "terminal", Icon: icons.Terminal, Title: "Terminal", TimeLabel: "5m"},
	}
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(LightTheme())
		PaneStrip(c, 400, []PaneTab{
			{Key: "files", Icon: icons.FolderOpen, Title: "Files"},
			{Key: "review", Icon: icons.FileDiff, Title: "Review"},
		}, 1, PaneStripOptions{
			Toggle: &PaneToggle{Icon: icons.PanelRight, Label: "Toggle side pane"},
			Overview: &PaneOverviewOptions{
				Open: &open, Query: &query, FocusQuery: &focus,
				Tabs: tabs, RecentClosed: recent,
				OnActivate: func(k string) { activatedKeys = append(activatedKeys, k) },
				OnClose:    func(k string) { closedKeys = append(closedKeys, k) },
				OnReopen:   func(k string) { reopenedKeys = append(reopenedKeys, k) },
			},
		})
	}, 520, 520)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	if open || tt.HasText("Recently closed tabs") {
		t.Fatalf("overview started open")
	}

	openOverview := func() {
		t.Helper()
		if err := tt.Click("Search tabs"); err != nil {
			t.Fatalf("click overview trigger: %v", err)
		}
		tt.Frame()
		if !open {
			t.Fatalf("trigger click did not open overview")
		}
	}
	openOverview()
	if active, _ := tt.TextInputActive(); !active {
		tt.Frame()
	}
	if active, _ := tt.TextInputActive(); !active {
		t.Errorf("search input is not focused on open")
	}

	// Geometry: input is 29 right and 9 down from trigger's inner reference
	// (trigger left == panel left; input top is 9 below trigger bottom:
	// 4 sideOffset + 1 panel border + 4 wrapper pad), input height 32.
	btn, _ := tt.Access("Search tabs")
	inInfo, ok := tt.Access("Search tabs...")
	if !ok {
		t.Fatalf("overview search input missing: %q", tt.Texts())
	}
	if !paneNear(inInfo.Bounds.X-btn.Bounds.X, 29, 0.6) {
		t.Errorf("input X from trigger X = %v, want 29", inInfo.Bounds.X-btn.Bounds.X)
	}
	if !paneNear(inInfo.Bounds.Y-(btn.Bounds.Y+btn.Bounds.H), 9, 0.6) {
		t.Errorf("input Y below trigger bottom = %v, want 9 (4 offset + 1 border + 4 pad)",
			inInfo.Bounds.Y-(btn.Bounds.Y+btn.Bounds.H))
	}
	if !paneNear(inInfo.Bounds.H, 32, 0.6) {
		t.Errorf("search input height = %v, want 32 (h-8)", inInfo.Bounds.H)
	}
	panelLeft := btn.Bounds.X
	filesRow, ok := paneRoleNamedInside(tt, "Files", panelLeft, inInfo.Bounds.Y+inInfo.Bounds.H, panelLeft+PaneOverviewPanelWidth)
	if !ok {
		t.Fatalf("Files overview row missing inside panel: %+v", tt.AccessAll())
	}
	// Row width 278 = 288 - 2 border - 8 (group p-1 each side), X = panelLeft + 5.
	if !paneNear(filesRow.Bounds.X, panelLeft+5, 0.6) || !paneNear(filesRow.Bounds.W, 278, 0.6) {
		t.Errorf("overview row box = %+v, want X=panelLeft+5 W=278 (panel 288)", filesRow.Bounds)
	}
	if !paneNear(filesRow.Bounds.H, 32, 1) {
		t.Errorf("overview row height = %v, want ~32 (min-h-8)", filesRow.Bounds.H)
	}
	if !tt.HasText("Open tabs") || !tt.HasText("Recently closed tabs") {
		t.Fatalf("missing group headings: %q", tt.Texts())
	}

	// Close button inside Files row: 20x20, 8 from row's right edge, does
	// not dismiss the popover and fires only OnClose.
	closeR, ok := tt.Find("Close Files")
	if !ok {
		t.Fatalf("overview row close button missing: %q", tt.Texts())
	}
	if !paneNear(closeR.W, 20, 0.5) || !paneNear((filesRow.Bounds.X+filesRow.Bounds.W)-(closeR.X+closeR.W), 8, 0.6) {
		t.Errorf("overview close box = %+v, want W=20 and 8 from row right", closeR)
	}
	tt.ClickAt(closeR.X+closeR.W/2, closeR.Y+closeR.H/2)
	tt.Frame()
	if !slices.Equal(closedKeys, []string{"files"}) {
		t.Errorf("close keys = %v, want [files]", closedKeys)
	}
	if !open {
		t.Errorf("closing a row from overview dismissed the popover")
	}

	// Search "term" filters out all open rows (their group disappears) and
	// keeps the recent Terminal group.
	tt.ClickAt(inInfo.Bounds.X+inInfo.Bounds.W/2, inInfo.Bounds.Y+inInfo.Bounds.H/2)
	tt.Frame()
	tt.Type("term")
	tt.Frame()
	if query != "term" {
		t.Fatalf("typed query = %q, want term", query)
	}
	if tt.HasText("Open tabs") {
		t.Errorf("empty filtered open group still rendered its heading: %q", tt.Texts())
	}
	if !tt.HasText("Recently closed tabs") || !tt.HasText("Terminal") {
		t.Errorf("filtered recent tab missing: %q", tt.Texts())
	}

	// No-result branch renders the Open tabs heading + empty message, with
	// neither open rows nor recent heading.
	query = "zzz-no-match"
	tt.Frame()
	if !tt.HasText("No tabs found.") || !tt.HasText("Open tabs") || tt.HasText("Recently closed tabs") {
		t.Errorf("no-results branch wrong: %q", tt.Texts())
	}

	// Escape while input is focused closes the popover and resets query.
	if err := tt.Click("Search tabs..."); err != nil {
		t.Fatalf("click search input to focus: %v", err)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if open || query != "" {
		t.Fatalf("Escape left open=%v query=%q, want closed and empty", open, query)
	}

	// Reopen (query starts clean), activate Files row via its body.
	openOverview()
	filesRow, ok = paneRoleNamedInside(tt, "Files", panelLeft, inInfo.Bounds.Y+inInfo.Bounds.H, panelLeft+PaneOverviewPanelWidth)
	if !ok {
		t.Fatalf("Files row missing after reopen")
	}
	tt.ClickAt(filesRow.Bounds.X+30, filesRow.Bounds.Y+filesRow.Bounds.H/2)
	tt.Frame()
	if !slices.Equal(activatedKeys, []string{"files"}) || open {
		t.Fatalf("activate row result: activated=%v open=%v", activatedKeys, open)
	}

	// Reopen and click the recent-closed row to reopen Terminal.
	openOverview()
	termRow, ok := paneRoleNamedInside(tt, "Terminal", panelLeft, inInfo.Bounds.Y+inInfo.Bounds.H, panelLeft+PaneOverviewPanelWidth)
	if !ok {
		t.Fatalf("Terminal recent row missing")
	}
	tt.ClickAt(termRow.Bounds.X+30, termRow.Bounds.Y+termRow.Bounds.H/2)
	tt.Frame()
	if !slices.Equal(reopenedKeys, []string{"terminal"}) || open {
		t.Fatalf("reopen row result: reopened=%v open=%v", reopenedKeys, open)
	}

	// Outside press dismisses the popover and resets its query.
	openOverview()
	tt.Type("rev")
	tt.Frame()
	if query != "rev" {
		t.Fatalf("query after typing = %q, want rev", query)
	}
	tt.ClickAt(450, 450)
	tt.Frame()
	if open || query != "" {
		t.Errorf("outside press left open=%v query=%q, want false and empty", open, query)
	}
}

// TestPaneStripDarkThemeSelectedAndHoverPaintsZaiTokens renders the dark
// Zai palette and proves painted pixels equal --color-selected (10% white)
// and --color-hover (5% white), not the heavier SurfacePressed (14%) or
// SurfaceHover (10%) tokens that previously stood in for them.
func TestPaneStripDarkThemeSelectedAndHoverPaintsZaiTokens(t *testing.T) {
	t.Parallel()
	dark := DarkTheme()
	stripW := float32(340)
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(dark)
		ui.Column(c).Fill().Background(dark.Background).Children(func() {
			PaneStrip(c, stripW, []PaneTab{
				{Key: "a", Icon: icons.FolderOpen, Title: "Alpha"},
				{Key: "b", Icon: icons.FileDiff, Title: "Beta"},
			}, 1, PaneStripOptions{
				Toggle:   &PaneToggle{Icon: icons.PanelRight, Label: "Toggle side pane"},
				Overview: &PaneOverviewOptions{},
			})
		})
	}, int(stripW), 120)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	tabA, _ := tt.Access("Alpha")
	tabB, _ := tt.Access("Beta")
	wantSelected := paneSelectedFill(dark).Over(dark.Background)
	panePixelNear(t, tt.Image(), int(tabB.Bounds.X+tabB.Bounds.W-40), int(tabB.Bounds.Y+tabB.Bounds.H/2), wantSelected, 2)
	// Non-selected interior equals the page background exactly.
	panePixelNear(t, tt.Image(), int(tabA.Bounds.X+tabA.Bounds.W-30), int(tabA.Bounds.Y+tabA.Bounds.H/2), dark.Background, 1)

	tt.Move(tabA.Bounds.X+45, tabA.Bounds.Y+tabA.Bounds.H/2)
	tt.Frame()
	// Tab width (340-80-36)/2 = 112 -> X + 72 is left of the close button
	// (close outer left is 112-25 = 87 from tab left) and right of title.
	panePixelNear(t, tt.Image(), int(tabA.Bounds.X+72), int(tabA.Bounds.Y+tabA.Bounds.H/2),
		HoverFill(dark).Over(dark.Background), 2)
}
