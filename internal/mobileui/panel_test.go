package mobileui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/audit"
)

// TestMobileFilesSheetTreeScrolls protects the files tab's touch parity: the
// tree listing taller than the sheet scrolls under a finger drag. The sheet
// body must carry the detent's bounded height into the pane — a content-high
// tree has nothing to scroll and the drag falls through to the sheet handle.
func TestMobileFilesSheetTreeScrolls(t *testing.T) {
	h := newMobileHarness(t)
	var items []string
	for i := 0; i < 60; i++ {
		items = append(items, fmt.Sprintf(`{"name":"file%02d.go","kind":"file","size":1}`, i))
	}
	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/files", 200,
		`{"items":[`+strings.Join(items, ",")+`]}`)
	if err := h.tt.Click("Toggle side pane"); err != nil {
		t.Fatalf("open the panel: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Files") }, "the panel to open")
	if err := h.tt.Click("Files"); err != nil {
		t.Fatalf("open the files tab: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("file00.go") }, "the root listing")
	overlaySettle(h.tt)

	before, ok := h.tt.Find("file59.go")
	if !ok {
		t.Fatalf("the last row is missing: %q", h.tt.Texts())
	}
	// newMobileHarness renders at 390x844, so a laid-out row below 844 sits
	// outside the window until the reader scrolls the tree.
	const winH = 844
	if before.Y <= winH {
		t.Fatalf("the last row starts inside the window before scrolling: %+v", before)
	}
	h.tt.FingerDown(150, 500)
	for y := 500; y >= 200; y -= 50 {
		h.tt.FingerMove(150, float32(y))
		h.tt.Frame()
	}
	h.tt.FingerUp(150, 200)
	h.tt.Frame()
	after, ok := h.tt.Find("file59.go")
	if !ok {
		t.Fatalf("the last row vanished: %q", h.tt.Texts())
	}
	if after.Y >= before.Y {
		t.Errorf("the tree did not scroll: file59 at %+v before, %+v after the drag", before, after)
	}
}

func scriptMobileFileFixture(h *mobileHarness) {
	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/files", 200,
		`{"items":[{"name":"main.go","kind":"file","size":140},{"name":"notes.txt","kind":"file","size":10}]}`)
	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/files/content", 200,
		`{"path":"main.go","size":140,"text":"package main\n\nfunc main() {\n\tprintln(\"a deliberately long line so wrap matters on narrow screens\")\n}\n"}`)
}

func clickMobileTreeFile(t *testing.T, tt *ui.Tester, path string) {
	t.Helper()
	row, ok := tt.AccessByRole(ui.RoleTreeItem, path)
	if !ok {
		t.Fatalf("tree item %q missing: %q", path, tt.Texts())
	}
	tt.ClickAt(row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2)
	tt.Frame()
}

func mobileFilesPanelOpen(m *Mobile) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.panelOpen
}

// TestMobileFilesSheetUsesFullWidthPreviewAndBack protects the phone Files
// sheet's narrow UX: width=0 from the sheet must NOT select the desktop split
// (which squeezed previews to ~165 DIP). Opening a file collapses the tree to
// a full-width preview with a 44-DIP back entry and quick wrap switch; Escape
// steps back to the tree before dismissing the sheet.
func TestMobileFilesSheetUsesFullWidthPreviewAndBack(t *testing.T) {
	h := newMobileHarness(t)
	scriptMobileFileFixture(h)
	h.m.openMobilePanelTab(mobilePanelTabFiles)
	overlaySettle(h.tt)
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleTreeItem, "main.go")
		return ok
	}, "the root file rows")

	treeRow, _ := h.tt.AccessByRole(ui.RoleTreeItem, "main.go")
	if treeRow.Bounds.W < 300 || treeRow.Bounds.H < 44 {
		t.Fatalf("phone tree row bounds = %+v, want full sheet width (>=300) and touch height (>=44)", treeRow.Bounds)
	}
	if h.tt.HasText("Select a file from the navigation") {
		t.Fatalf("phone sheet rendered the empty preview beside the tree instead of the single-pane tree")
	}

	clickMobileTreeFile(t, h.tt, "main.go")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleButton, "Back to file tree")
		return ok && tt.HasText("package main")
	}, "the full-width preview")

	if _, ok := h.tt.AccessByRole(ui.RoleTreeItem, "main.go"); ok {
		t.Errorf("phone preview still renders the tree column beside the file content")
	}
	back, _ := h.tt.AccessByRole(ui.RoleButton, "Back to file tree")
	wrap, wrapOK := h.tt.AccessByRole(ui.RoleButton, "Wrap lines")
	if !wrapOK || back.Bounds.W < 44 || back.Bounds.H < 44 || wrap.Bounds.W < 44 || wrap.Bounds.H < 44 {
		t.Fatalf("preview header touch controls: back=%+v wrap=%+v wrapOK=%v", back.Bounds, wrap.Bounds, wrapOK)
	}
	if wrap.Bounds.X-(back.Bounds.X+back.Bounds.W) < 180 || wrap.Bounds.X+wrap.Bounds.W > 390 {
		t.Errorf("preview toolbar did not span the phone width cleanly: back=%+v wrap=%+v", back.Bounds, wrap.Bounds)
	}
	for _, iss := range audit.Audit(h.tt.AccessAll(), audit.Options{
		Fixture: "mobile-files-sheet-preview", WindowW: 390, WindowH: 844, MinHitSide: 44,
	}) {
		t.Errorf("phone files sheet audit %s: %s @ %+v", iss.Rule, iss.Detail, iss.Bounds)
	}

	if err := h.tt.Click("Wrap lines"); err != nil {
		t.Fatalf("toggle wrap from the preview toolbar: %v", err)
	}
	h.tt.Frame()
	h.m.mu.Lock()
	wrapped := h.m.filesPanel.viewWrap
	h.m.mu.Unlock()
	if !wrapped {
		t.Errorf("quick wrap button left viewWrap=false")
	}

	// Escape while the preview is showing steps back to the tree and keeps the
	// sheet open; Escape from the tree dismisses the sheet.
	pressOverlayEscape(h.tt)
	if !mobileFilesPanelOpen(h.m) {
		t.Fatal("first Escape dismissed the whole sheet instead of returning to the tree")
	}
	if _, ok := h.tt.AccessByRole(ui.RoleTreeItem, "main.go"); !ok {
		t.Fatalf("first Escape did not bring back the tree: %q", h.tt.Texts())
	}
	pressOverlayEscape(h.tt)
	h.tt.Frame()
	if mobileFilesPanelOpen(h.m) {
		t.Error("second Escape from the tree did not dismiss the phone sheet")
	}
}

// TestMobileTabletFilesNarrowBreakpointAndWideSplit protects both sides of
// the 384-DIP tablet right-pane threshold: below it the pane is single-pane
// with touch controls; at/above it the resizable split stays available and
// shrinking back into narrow mode never restores the squeezed preview.
func TestMobileTabletFilesNarrowBreakpointAndWideSplit(t *testing.T) {
	h := newMobileHarness(t)
	scriptMobileFileFixture(h)
	h.tt.SetSize(1024, 768)
	h.tt.Frame()
	h.m.mu.Lock()
	h.m.panelWidth = 340
	h.m.mu.Unlock()
	h.m.openMobilePanelTab(mobilePanelTabFiles)
	h.tt.Frame()
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleTreeItem, "main.go")
		return ok
	}, "the tablet narrow tree")

	if h.tt.HasText("Select a file from the navigation") {
		t.Fatalf("340-DIP tablet pane rendered a side-by-side empty preview beside its tree")
	}
	clickMobileTreeFile(t, h.tt, "main.go")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleButton, "Back to file tree")
		return ok && tt.HasText("package main")
	}, "the tablet narrow preview")
	if _, ok := h.tt.AccessByRole(ui.RoleTreeItem, "main.go"); ok {
		t.Errorf("340-DIP tablet preview kept the tree visible")
	}

	// Widen past 384: explicit show-navigation restores the side-by-side split.
	h.m.mu.Lock()
	h.m.panelWidth = 440
	h.m.mu.Unlock()
	h.tt.Frame()
	showNav, ok := h.tt.AccessByRole(ui.RoleButton, "Show file navigation")
	if !ok {
		t.Fatalf("wide tablet preview lost its show-navigation button: %q", h.tt.Texts())
	}
	h.tt.ClickAt(showNav.Bounds.X+showNav.Bounds.W/2, showNav.Bounds.Y+showNav.Bounds.H/2)
	h.tt.Frame()
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleTreeItem, "main.go")
		return ok && tt.HasText("package main")
	}, "the wide tablet split showing tree and preview together")

	// Shrink back below 384: narrow mode resumes single-pane switching.
	h.m.mu.Lock()
	h.m.panelWidth = 360
	h.m.mu.Unlock()
	h.tt.Frame()
	h.tt.Frame()
	if _, ok := h.tt.AccessByRole(ui.RoleTreeItem, "main.go"); !ok {
		t.Fatalf("narrowed tablet pane with navOpen=true did not show the tree")
	}
	clickMobileTreeFile(t, h.tt, "main.go")
	h.tt.Frame()
	if _, ok := h.tt.AccessByRole(ui.RoleTreeItem, "main.go"); ok {
		t.Errorf("narrowed tablet pane reopened a file without collapsing the tree")
	}
}
