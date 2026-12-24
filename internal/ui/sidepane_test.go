package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The side pane's shell contract: closed by default, opened with the
// launcher, tabs opened and closed like the reference's, the strip at the
// measured geometry, and the review tab reading the session's changes.

// settledSidePaneCardW returns the card's expected border-box width for a
// window width at the default share: SplitPercent measures 45% of the room
// left after SplitGap(4), and the outer wrapper keeps 4 DIP on the right.
func settledSidePaneCardW(windowW float32) float32 {
	return (windowW-sidebarWidth-paneOuterInset)*clientui.PaneDefaultPercent/100 - paneOuterInset
}

// awaitSettledSidePaneCard waits until the rest split (not the open
// animation's slot) mounts and both its slot and the card's measured inner
// width have settled.
func awaitSettledSidePaneCard(t *testing.T, h *desktopHarness, wantW float32) (ui.Rect, ui.Rect) {
	t.Helper()
	tt := h.tt
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		p, ok := tt.Access("Side pane")
		_, div := tt.Access("Divider")
		return ok && div && p.Bounds.W >= wantW-1 && p.Bounds.W <= wantW+1
	}, "the side pane card to settle at its width")
	// paneOuter reads outer.Bounds() from the frame before; advance until
	// consecutive frames agree on the card's width.
	last := float32(-1)
	for i := 0; i < 6; i++ {
		tt.Frame()
		p, _ := tt.Access("Side pane")
		if p.Bounds.W == last && p.Bounds.W >= wantW-1.5 && p.Bounds.W <= wantW+1.5 {
			break
		}
		last = p.Bounds.W
	}
	p, ok := tt.Access("Side pane")
	if !ok {
		t.Fatalf("the side pane card is missing: %q", tt.Texts())
	}
	div, ok := tt.Access("Divider")
	if !ok {
		t.Fatalf("the pane divider is missing: %v", tt.Texts())
	}
	return p.Bounds, div.Bounds
}

// TestSidePaneDefaultsToClosedAndOpensTheLauncher protects the reference's
// default: a fresh shell shows no pane, the header carries the toggle, and
// opening it with no tabs shows the launcher inside the floating card.
func TestSidePaneDefaultsToClosedAndOpensTheLauncher(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()
	if _, ok := tt.Access("Side pane"); ok {
		t.Fatalf("the pane is open on a fresh shell")
	}
	if err := tt.Click("Toggle side pane"); err != nil {
		t.Fatalf("click the header toggle: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("New tab") },
		"the launcher tab to open")
	// The open animation ends at the saved share of the body; measure
	// only once it rests there inside the rounded, bordered outer card.
	want := settledSidePaneCardW(1280)
	paneB, divB := awaitSettledSidePaneCard(t, h, want)
	pane, ok := tt.Access("Side pane")
	if !ok || pane.Bounds != paneB {
		t.Fatalf("the pane is missing after settling")
	}
	// The pane opens at its saved share of the body, with 4-DIP gutters on
	// top, right and bottom (ZCode h-1 / pr-1 / pb-1 around the card).
	if pane.Bounds.W < clientui.PaneMinWidth || pane.Bounds.W > want+1 {
		t.Errorf("card outer width = %v, want about %v", pane.Bounds.W, want)
	}
	near := func(got, want float32) bool { return got >= want-1 && got <= want+1 }
	if !near(pane.Bounds.Y, paneOuterInset) {
		t.Errorf("card top = %v, want the 4 DIP top gutter", pane.Bounds.Y)
	}
	if !near(1280-(pane.Bounds.X+pane.Bounds.W), paneOuterInset) {
		t.Errorf("card right gutter = %v, want 4", 1280-(pane.Bounds.X+pane.Bounds.W))
	}
	if !near(820-(pane.Bounds.Y+pane.Bounds.H), paneOuterInset) {
		t.Errorf("card bottom gutter = %v, want 4", 820-(pane.Bounds.Y+pane.Bounds.H))
	}
	// The divider sits in the 4 DIP gutter without its own line; the card's
	// own 1px border paints at the card's outer left edge.
	if !near(divB.X+divB.W/2, pane.Bounds.X-paneOuterInset/2) {
		t.Errorf("divider center = %v, want the gutter midpoint %v", divB.X+divB.W/2, pane.Bounds.X-paneOuterInset/2)
	}
	// The card's 1px border paints 10% border over the page (~224 on light
	// #f8f8f8); card X can be fractional so scan the 5 columns around its
	// outer edge for the border column rather than truncating X.
	minR, minG, minB := uint32(255), uint32(255), uint32(255)
	midY := int(pane.Bounds.Y + pane.Bounds.H/2)
	for x := int(pane.Bounds.X) - 2; x <= int(pane.Bounds.X)+3; x++ {
		r, g, b, _ := tt.Image().At(x, midY).RGBA()
		if r>>8 < minR {
			minR, minG, minB = r>>8, g>>8, b>>8
		}
	}
	if minR < 220 || minR > 228 || minG != minR || minB != minR {
		t.Errorf("card left border minimum RGB = (%d,%d,%d), want neutral ~224 border over #f8f8f8", minR, minG, minB)
	}
	// The launcher offers the workspace's tools.
	for _, want := range []string{"Files", "Review"} {
		if !tt.HasText(want) {
			t.Errorf("the launcher is missing %q: %q", want, tt.Texts())
		}
	}
	// The toggle moved into the strip: the visible toggle now lives
	// inside the pane, not in the header band before it.
	toggle, ok := tt.Access("Toggle side pane")
	if !ok {
		t.Fatalf("the strip's toggle is missing: %q", tt.Texts())
	}
	if toggle.Bounds.X < pane.Bounds.X+pane.Bounds.W-64 {
		t.Errorf("the toggle still sits in the header: x=%v, pane starts at %v",
			toggle.Bounds.X, pane.Bounds.X)
	}
}

// TestSidePaneStripFollowsTheMeasuredSpec locks the strip's geometry: a
// 48-DIP band, a 40-DIP left overview slot, 28-DIP tabs left-aligned and
// capped at 156 from their fair share, inline "+" after the last tab,
// and the close button only on the active tab.
func TestSidePaneStripFollowsTheMeasuredSpec(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	h.d.mu.Lock()
	h.d.paneOpen = true
	h.d.mu.Unlock()
	h.d.openPaneWith(paneTabFiles)
	h.d.openPaneWith(paneTabReview)
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.Access("Review")
		return ok
	}, "both tabs to show")
	// The tabs share the settled split, not a mid-animation slot.
	paneB, _ := awaitSettledSidePaneCard(t, h, settledSidePaneCardW(1280))
	pane, ok := tt.Access("Side pane")
	if !ok || pane.Bounds != paneB {
		t.Fatalf("the pane is missing after settling")
	}

	tab, ok := tt.Access("Files")
	if !ok {
		t.Fatalf("the files tab is missing: %q", tt.Texts())
	}
	reviewTab, ok := tt.Access("Review")
	if !ok {
		t.Fatalf("the review tab is missing")
	}
	ov, ok := tt.Access("Search tabs")
	if !ok {
		t.Fatalf("the overview trigger is missing: %q", tt.Texts())
	}
	toggle, ok := tt.Access("Toggle side pane")
	if !ok {
		t.Fatalf("the strip toggle is missing")
	}
	add, ok := tt.Access("New tab")
	if !ok {
		t.Fatalf("the inline + button is missing: %q", tt.Texts())
	}
	near := func(got, want float32) bool { return got >= want-0.6 && got <= want+0.6 }
	innerLeft := pane.Bounds.X + paneCardBorder
	innerRight := pane.Bounds.X + pane.Bounds.W - paneCardBorder

	// Heights and vertical centers: every 28-tall control centers on the
	// 48 band (its bottom hairline shifts the center by half a DIP).
	if int(tab.Bounds.H) != int(clientui.PaneTabHeight) {
		t.Errorf("tab height = %v, want %v", tab.Bounds.H, clientui.PaneTabHeight)
	}
	if !near(tab.Bounds.Y-pane.Bounds.Y, 10.5) {
		t.Errorf("tab top inset from card = %v, want 10.5", tab.Bounds.Y-pane.Bounds.Y)
	}
	for name, b := range map[string]ui.Rect{
		"overview": ov.Bounds, "add": add.Bounds, "toggle": toggle.Bounds,
	} {
		if !near(b.H, 28) || !near(b.W, 28) {
			t.Errorf("%s size = %vx%v, want 28x28", name, b.W, b.H)
		}
		if !near(b.Y, tab.Bounds.Y) {
			t.Errorf("%s Y = %v, want aligned with tab Y %v", name, b.Y, tab.Bounds.Y)
		}
	}

	// Slot positions: overview button at pl-2 (8 inside the inner border),
	// first tab after the 40-DIP left slot, second tab + 4 gap, inline "+"
	// + 4 after the last tab, toggle at pr-2 (8 inside inner border).
	if !near(ov.Bounds.X-innerLeft, 8) {
		t.Errorf("overview left inset = %v, want 8", ov.Bounds.X-innerLeft)
	}
	if !near(tab.Bounds.X-innerLeft, clientui.PaneOverviewSlotWidth) {
		t.Errorf("first tab X from inner left = %v, want the 40 slot", tab.Bounds.X-innerLeft)
	}
	if !near(reviewTab.Bounds.X-(tab.Bounds.X+tab.Bounds.W), clientui.PaneTabGap) {
		t.Errorf("gap between tabs = %v, want 4", reviewTab.Bounds.X-(tab.Bounds.X+tab.Bounds.W))
	}
	if !near(add.Bounds.X-(reviewTab.Bounds.X+reviewTab.Bounds.W), clientui.PaneTabGap) {
		t.Errorf("+ offset after last tab = %v, want inline right after with gap 4",
			add.Bounds.X-(reviewTab.Bounds.X+reviewTab.Bounds.W))
	}
	if !near(innerRight-(toggle.Bounds.X+toggle.Bounds.W), 8) {
		t.Errorf("toggle right inset from inner right = %v, want pr-2 8", innerRight-(toggle.Bounds.X+toggle.Bounds.W))
	}

	// Tab width: two tabs share the middle viewport (inner width minus
	// left 40 and right 40) after the inline "+" (28) and 2 gaps (4 each),
	// capped at 156.
	viewportW := (pane.Bounds.W - 2*paneCardBorder) - clientui.PaneOverviewSlotWidth - 40
	wantTabW := (viewportW - 28 - 8) / 2
	if wantTabW > clientui.PaneTabBasisWidth {
		wantTabW = clientui.PaneTabBasisWidth
	}
	if !near(tab.Bounds.W, wantTabW) || !near(reviewTab.Bounds.W, wantTabW) {
		t.Errorf("tab widths = %v, %v, want %v", tab.Bounds.W, reviewTab.Bounds.W, wantTabW)
	}

	// Only the active tab carries its close button, an icon-xs 20 box 5
	// DIP from the tab's outer right (1 border + right-1 4).
	closeR, hasClose := tt.Find("Close Review")
	if !tt.HasText("Close Review") || !hasClose {
		t.Errorf("the active tab is missing its close button: %q", tt.Texts())
	} else {
		if !near(closeR.W, 20) || !near(closeR.H, 20) {
			t.Errorf("close box = %vx%v, want 20x20", closeR.W, closeR.H)
		}
		if !near((reviewTab.Bounds.X+reviewTab.Bounds.W)-(closeR.X+closeR.W), 5) {
			t.Errorf("close outer-right inset = %v, want 5",
				(reviewTab.Bounds.X+reviewTab.Bounds.W)-(closeR.X+closeR.W))
		}
		if !near(closeR.Y, reviewTab.Bounds.Y+4) {
			t.Errorf("close Y = %v, want tab Y + 4 (%v)", closeR.Y, reviewTab.Bounds.Y+4)
		}
	}
	if tt.HasText("Close Files") {
		t.Errorf("an inactive tab carries a close button")
	}
}

// TestSidePaneTabLifecycleWalksTheLauncher walks the tab model's states:
// a launcher click opens the tool's tab, closing the last tab returns the
// launcher, and closing the launcher closes the pane.
func TestSidePaneTabLifecycleWalksTheLauncher(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	h.d.mu.Lock()
	h.d.paneOpen = true
	h.d.mu.Unlock()
	h.d.openPaneWith(paneTabLauncher)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("Open") },
		"the launcher to show")

	// A launcher tool opens its tab and activates it.
	if err := tt.Click("Review"); err != nil {
		t.Fatalf("open the review tool: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("Changes from") },
		"the review tab to open")
	if got := h.d.paneActiveKind(); got != paneTabReview {
		t.Errorf("active tab = %q, want review", got)
	}

	// Closing the review tab leaves the launcher as the active tab.
	if err := tt.Click("Close Review"); err != nil {
		t.Fatalf("close the review tab: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("New tab") },
		"the launcher to come back")
	if got := h.d.paneActiveKind(); got != paneTabLauncher {
		t.Errorf("active tab after close = %q, want launcher", got)
	}

	// Closing the launcher closes the pane.
	if err := tt.Click("Close New tab"); err != nil {
		t.Fatalf("close the launcher: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.Access("Side pane")
		return !ok
	}, "the pane to close")
	if h.d.paneOpenNow() {
		t.Errorf("the pane is still open after its last tab closed")
	}
	// The header carries the toggle again once the pane is closed.
	if err := tt.Click("Toggle side pane"); err != nil {
		t.Fatalf("click the header toggle after close: %v", err)
	}
}

// TestSidePaneReviewFetchesAndExpands covers the review tab's data flow:
// the read starts when the tab activates, the rows render with their
// counts, a row click expands its inline diff, and the refresh refetches.
func TestSidePaneReviewFetchesAndExpands(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/changes", 200, wireReviewChanges())
	tt := h.tt
	openPaneOn(t, h, paneTabReview)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("main.go") },
		"the changed-file list")

	// The rows carry their per-file counts and the review tab its badge.
	row, ok := tt.Access("main.go")
	if !ok {
		t.Fatalf("the file row is missing: %q", tt.Texts())
	}
	if int(row.Bounds.H) != int(clientui.ReviewRowHeight) {
		t.Errorf("row height = %v, want %v", row.Bounds.H, clientui.ReviewRowHeight)
	}
	for _, want := range []string{"+2", "−1", "lib/new.go", "+1"} {
		if !tt.HasText(want) {
			t.Errorf("the rows are missing %q: %q", want, tt.Texts())
		}
	}
	if !tt.HasText("Changes from") {
		t.Errorf("the scope select is missing: %q", tt.Texts())
	}

	// A row click expands the file's own diff.
	if err := tt.Click("main.go"); err != nil {
		t.Fatalf("expand the file: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("+func new() {}") },
		"the inline diff to open")
	for _, want := range []string{"-func old() {}", "diff --git a/main.go b/main.go"} {
		if !tt.HasText(want) {
			t.Errorf("the diff is missing %q: %q", want, tt.Texts())
		}
	}

	// The refresh refetches once, and the list does not refetch on a
	// reframe.
	hits := h.fake.getHits("/api/v1/sessions/" + wireSession + "/changes")
	tt.Frame()
	if got := h.fake.getHits("/api/v1/sessions/" + wireSession + "/changes"); got != hits {
		t.Errorf("a reframe refetched the changes: %d then %d", hits, got)
	}
	if err := tt.Click("Refresh changes"); err != nil {
		t.Fatalf("click refresh: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return h.fake.getHits("/api/v1/sessions/"+wireSession+"/changes") == hits+1
	}, "the refresh to reach the server")
}

// TestSidePaneReviewStatesCoverTheReads covers the fetch's other faces:
// an empty read, a non-Git directory, and a failure with its retry.
func TestSidePaneReviewStatesCoverTheReads(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		h := newDesktopHarness(t)
		h.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/changes", 200, `{"files":[]}`)
		openPaneOn(t, h, paneTabReview)
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("No file changes") },
			"the empty state")
	})

	t.Run("not git", func(t *testing.T) {
		h := newDesktopHarness(t)
		h.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/changes", 409,
			`{"error":{"type":"conflict","code":"snapshots_disabled","message":"snapshots and revert are unavailable for this session directory"}}`)
		openPaneOn(t, h, paneTabReview)
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("Not a Git repository") },
			"the non-Git state")
	})

	t.Run("failure with retry", func(t *testing.T) {
		h := newDesktopHarness(t)
		h.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/changes", 500,
			`{"error":{"type":"internal","code":"internal_error","message":"the diff did not compute"}}`)
		openPaneOn(t, h, paneTabReview)
		awaitPanel(t, h, func(tt *ui.Tester) bool {
			return tt.HasText("Changes unavailable") && tt.HasText("the diff did not compute")
		}, "the failure state")
		h.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/changes", 200,
			`{"files":[{"path":"main.go","status":"modified","added":1,"removed":0,"binary":false,"diff":"diff --git a/main.go b/main.go\n"}]}`)
		if err := h.tt.Click("Retry"); err != nil {
			t.Fatalf("click retry: %v", err)
		}
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("main.go") },
			"the retry to recover")
	})
}

// TestSidePaneReviewStagedRevertHidesTheLiveList protects the staged
// revert's face: while one is staged the tab shows the banner and the
// staged plan, and reads nothing about the restored worktree.
func TestSidePaneReviewStagedRevertHidesTheLiveList(t *testing.T) {
	h := newDesktopHarnessWith(t, wireStagedRevertSync())
	h.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/changes", 200, wireReviewChanges())
	tt := h.tt
	openPaneOn(t, h, paneTabReview)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("A revert is staged") },
		"the staged banner")
	for _, want := range []string{"main.go", "lib/new.go", "Commit revert", "Cancel revert"} {
		if !tt.HasText(want) {
			t.Errorf("the staged view is missing %q: %q", want, tt.Texts())
		}
	}
	// The live list and its controls stay out while the revert is staged.
	for _, absent := range []string{"Changes from", "Refresh changes"} {
		if tt.HasText(absent) {
			t.Errorf("the staged view shows %q", absent)
		}
	}
	if got := h.fake.getHits("/api/v1/sessions/" + wireSession + "/changes"); got != 0 {
		t.Errorf("the staged state fetched the live changes %d times", got)
	}
}

// TestSidePaneResizesAndRemembers drags the pane's divider and expects the
// saved width to follow, the way the terminal height's test does.
func TestSidePaneResizesAndRemembers(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	h.d.mu.Lock()
	h.d.paneOpen = true
	h.d.mu.Unlock()
	h.d.openPaneWith(paneTabFiles)
	// Wait for the rest split's divider (the animation slot has no
	// divider and also carries the Side pane label now).
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.Access("Divider")
		return ok
	}, "the pane split to mount")
	tt.Frame()
	divider, ok := tt.Access("Divider")
	if !ok {
		t.Fatalf("the pane divider is missing: %v", tt.Texts())
	}
	before := h.d.panePercent
	x := divider.Bounds.X + divider.Bounds.W/2
	y := divider.Bounds.Y + divider.Bounds.H/2
	// The second pane is the pane itself: dragging the divider toward it
	// widens it, the way the terminal's drag toward the bottom grows it.
	tt.Press(x, y)
	tt.Move(x-120, y)
	tt.Frame()
	tt.Release(x-120, y)
	tt.Frame()
	after := h.d.panePercent
	if after <= before {
		t.Fatalf("the drag left the pane at %v%%, from %v%%", after, before)
	}

	// The width settles into the preferences after the drag's pause.
	tt.Advance(time.Second)
	tt.Frame()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := loadPrefs(h.d.prefsPath).PanePercent; got == after {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the saved pane width = %v, want %v",
				loadPrefs(h.d.prefsPath).PanePercent, after)
		}
		tt.Advance(time.Second)
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
}

// wireReviewChanges is the review tab's changes read: two changed files,
// the second added, each with its own diff.
func wireReviewChanges() string {
	return `{"baseSnapshotID":"snap_0192f3a0-7b1c-7d2e-8f3a-123456789abc","files":[
	  {"path":"main.go","status":"modified","added":2,"removed":1,"binary":false,
	   "diff":"diff --git a/main.go b/main.go\nindex 111..222 100644\n--- a/main.go\n+++ b/main.go\n@@ -1,2 +1,3 @@\n package main\n-func old() {}\n+func new() {}\n+// added\n"},
	  {"path":"lib/new.go","status":"added","added":1,"removed":0,"binary":false,
	   "diff":"diff --git a/lib/new.go b/lib/new.go\nnew file mode 100644\nindex 000..333\n--- /dev/null\n+++ b/lib/new.go\n@@ -0,0 +1,1 @@\n+package lib\n"
	  }]}`
}

// TestPaneRecentClosedHistoryDedupCapAndExclusions protects the in-memory
// model rules ported from ZCode's rememberClosedSidePaneTabs: newest first,
// dedup by tab id/kind, cap of 8, launcher and attachment kinds excluded,
// and per-workspace isolation.
func TestPaneRecentClosedHistoryDedupCapAndExclusions(t *testing.T) {
	t.Parallel()
	d := &Desktop{paneWorkspace: "w1"}
	d.mu.Lock()
	d.recentClosedPaneTabs = map[string][]paneClosedPaneTab{"w1": {}}
	d.rememberClosedPaneTabLocked(paneTabLauncher)
	d.rememberClosedPaneTabLocked("att:file-1")
	for i := 0; i < 10; i++ {
		d.rememberClosedPaneTabLocked("kind-" + string(rune('a'+i)))
	}
	// Re-close kind-c: moves to front without duplicating.
	d.rememberClosedPaneTabLocked("kind-c")
	list := append([]paneClosedPaneTab(nil), d.recentClosedPaneTabs["w1"]...)
	w2len := len(d.recentClosedPaneTabs["w2"])
	d.mu.Unlock()

	if len(list) != paneRecentClosedLimit {
		t.Fatalf("recent list length = %d, want cap %d", len(list), paneRecentClosedLimit)
	}
	seen := map[string]bool{}
	for _, e := range list {
		if seen[e.kind] {
			t.Errorf("duplicate kind %q in recent list", e.kind)
		}
		seen[e.kind] = true
		if e.kind == paneTabLauncher || e.kind == "att:file-1" {
			t.Errorf("excluded kind %q recorded", e.kind)
		}
	}
	if list[0].kind != "kind-c" || list[len(list)-1].kind != "kind-d" {
		t.Errorf("recent order head/tail = %q/%q, want kind-c first and kind-d last after evicting b/a",
			list[0].kind, list[len(list)-1].kind)
	}
	if seen["kind-a"] || seen["kind-b"] {
		t.Errorf("cap 8 did not evict the oldest kinds kind-a and kind-b")
	}
	if w2len != 0 {
		t.Errorf("workspace w2 inherited %d recent entries from w1", w2len)
	}
}

// TestSidePaneOverviewTracksCloseHistoryAndReopens drives the desktop flow:
// closing a strip tab puts it in the overview's Recently closed group, and
// clicking that row reopens and activates the tab, removes the history
// entry, and closes the popover.
func TestSidePaneOverviewTracksCloseHistoryAndReopens(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	h.d.mu.Lock()
	h.d.paneOpen = true
	h.d.mu.Unlock()
	h.d.openPaneWith(paneTabFiles)
	h.d.openPaneWith(paneTabReview)
	awaitSettledSidePaneCard(t, h, settledSidePaneCardW(1280))

	// Close the active Review tab from the strip's close button.
	closeR, ok := tt.Find("Close Review")
	if !ok {
		t.Fatalf("strip Review close button missing: %q", tt.Texts())
	}
	tt.ClickAt(closeR.X+closeR.W/2, closeR.Y+closeR.H/2)
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return h.d.paneActiveKind() == paneTabFiles
	}, "closing Review to activate Files")

	// Also open and close the launcher: launcher must NOT enter history.
	h.d.openPaneWith(paneTabLauncher)
	h.d.mu.Lock()
	lcIdx := -1
	for i, k := range h.d.paneTabs {
		if k == paneTabLauncher {
			lcIdx = i
		}
	}
	h.d.mu.Unlock()
	h.d.closePaneTab(lcIdx)
	h.d.mu.Lock()
	recentLen := len(h.d.recentClosedPaneTabs[h.d.paneWorkspace])
	h.d.mu.Unlock()
	if recentLen != 1 {
		t.Fatalf("recent closed after closing review+launcher has %d entries, want 1 (launcher excluded)", recentLen)
	}

	// Open overview: both headings and the Review recent row render.
	if err := tt.Click("Search tabs"); err != nil {
		t.Fatalf("click overview trigger: %v", err)
	}
	tt.Frame()
	if !h.d.overviewOpen {
		t.Fatalf("overview did not open")
	}
	if !tt.HasText("Open tabs") || !tt.HasText("Recently closed tabs") {
		t.Fatalf("overview missing headings: %q", tt.Texts())
	}
	btn, _ := tt.Access("Search tabs")
	inInfo, ok := tt.Access("Search tabs...")
	if !ok {
		t.Fatalf("overview search input missing")
	}
	panelLeft := btn.Bounds.X
	minRowY := inInfo.Bounds.Y + inInfo.Bounds.H
	var reviewRow ui.AccessInfo
	found := false
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && info.Name == "Review" &&
			info.Bounds.X >= panelLeft && info.Bounds.X < panelLeft+clientui.PaneOverviewPanelWidth &&
			info.Bounds.Y >= minRowY && info.Bounds.W > 0 {
			reviewRow = info
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("recent Review row not found in overview: %+v", tt.AccessAll())
	}
	tt.ClickAt(reviewRow.Bounds.X+30, reviewRow.Bounds.Y+reviewRow.Bounds.H/2)
	tt.Frame()

	if got := h.d.paneActiveKind(); got != paneTabReview {
		t.Errorf("active tab after reopening Review = %q, want review", got)
	}
	if h.d.overviewOpen {
		t.Errorf("reopening a recent tab did not close the overview")
	}
	h.d.mu.Lock()
	rem := len(h.d.recentClosedPaneTabs[h.d.paneWorkspace])
	h.d.mu.Unlock()
	if rem != 0 {
		t.Errorf("reopened tab still in recent history (%d entries remain)", rem)
	}
}
