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

// TestSidePaneDefaultsToClosedAndOpensTheLauncher protects the reference's
// default: a fresh shell shows no pane, the header carries the toggle, and
// opening it with no tabs shows the launcher.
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
	// only once it rests there.
	want := float32(1280-sidebarWidth) * clientui.PaneDefaultPercent / 100
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		p, ok := tt.Access("Side pane")
		return ok && p.Bounds.W >= want-1
	}, "the pane to settle at its width")
	pane, ok := tt.Access("Side pane")
	if !ok {
		t.Fatalf("the pane is missing: %q", tt.Texts())
	}
	// The pane opens at its saved share of the body, within the split's
	// 240-DIP floor.
	if pane.Bounds.W < clientui.PaneMinWidth || pane.Bounds.W > want+1 {
		t.Errorf("pane width = %v, want about %v", pane.Bounds.W, want)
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
// 48-DIP band, 28-DIP tabs that share the strip from the 156-DIP basis,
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
	wantWidth := float32(1280-sidebarWidth) * clientui.PaneDefaultPercent / 100
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		p, ok := tt.Access("Side pane")
		return ok && p.Bounds.W >= wantWidth-1
	}, "the pane to settle at its width")

	tab, ok := tt.Access("Files")
	if !ok {
		t.Fatalf("the files tab is missing: %q", tt.Texts())
	}
	if int(tab.Bounds.H) != int(clientui.PaneTabHeight) {
		t.Errorf("tab height = %v, want %v", tab.Bounds.H, clientui.PaneTabHeight)
	}
	if tab.Bounds.W < clientui.PaneTabMinWidth || tab.Bounds.W > clientui.PaneTabBasisWidth+1 {
		t.Errorf("tab width = %v, want within [%v, %v]",
			tab.Bounds.W, clientui.PaneTabMinWidth, clientui.PaneTabBasisWidth)
	}
	// The tabs sit on the 48 band: the strip's bottom hairline costs one
	// DIP of the centering, so the inset rests at 9.5.
	pane, ok := tt.Access("Side pane")
	if !ok {
		t.Fatalf("the pane is missing")
	}
	if inset := tab.Bounds.Y - pane.Bounds.Y; inset < 9 || inset > 10.5 {
		t.Errorf("tab top inset = %v, want the 10-DIP centering minus the hairline", inset)
	}
	// Only the active tab carries its close button: the close lives
	// inside its tab button, so the texts — not the access tree — see it.
	if !tt.HasText("Close Review") {
		t.Errorf("the active tab is missing its close button: %q", tt.Texts())
	}
	if tt.HasText("Close Files") {
		t.Errorf("an inactive tab carries a close button")
	}
	// The review tab's actions open and close it without a fetch here: the
	// scope select and refresh live in the review tab's own tests.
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
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("Side pane") },
		"the pane to open")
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
