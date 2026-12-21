package mobileui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// wireChangesRoute scripts the session-changes read the review tab drives.
func wireChangesRoute(h *mobileHarness, body string) {
	h.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/changes", 200, body)
}

// TestMobileReviewTabShowsChanges protects the review tab's parity with the
// desktop side pane: the header's review action opens the panel on the
// review tab, the fetch fires, and the changed file's row shows.
func TestMobileReviewTabShowsChanges(t *testing.T) {
	h := newMobileHarness(t)
	wireChangesRoute(h, `{"files":[
	  {"path":"main.go","status":"modified","added":2,"removed":1,"binary":false,
	   "diff":"diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1 +1,2 @@\n package main\n+import \"fmt\"\n"}
	]}`)
	if err := h.tt.Click("Review changes"); err != nil {
		t.Fatalf("open the review tab: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("main.go") },
		"the changed file to show")
	if h.fake.getHits("/api/v1/sessions/"+wireSession+"/changes") == 0 {
		t.Errorf("the review fetch never fired")
	}
	// Expanding the row shows its diff, additions and deletions.
	if err := h.tt.Click("main.go"); err != nil {
		t.Fatalf("expand the file: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText(`+import "fmt"`) },
		"the diff to show")
}

// TestMobileFilesTabShowsTreeAndPreview protects the files tab's parity
// with the desktop side pane: the tree lists the workspace's root, opening
// a file fetches its preview, and the preview shows its text.
func TestMobileFilesTabShowsTreeAndPreview(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/files", 200,
		`{"items":[{"name":"docs","kind":"directory","size":0},{"name":"main.go","kind":"file","size":42}]}`)
	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/files/content", 200,
		`{"path":"main.go","size":42,"text":"package main\n"}`)
	if err := h.tt.Click("Review changes"); err != nil {
		t.Fatalf("open the panel: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Files") },
		"the panel to open")
	if err := h.tt.Click("Files"); err != nil {
		t.Fatalf("open the files tab: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("main.go") && tt.HasText("docs") },
		"the root listing to show")
	if err := h.tt.Click("main.go"); err != nil {
		t.Fatalf("open the file: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("package main") },
		"the preview to show")
}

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
	if err := h.tt.Click("Review changes"); err != nil {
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

// TestMobileSessionRowViewFiles protects the row's view-files action: it
// opens the session and shows the panel's Files tab, the desktop sidebar
// menu's view-files on the touch surface.
func TestMobileSessionRowViewFiles(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/files", 200,
		`{"items":[{"name":"main.go","kind":"file","size":42}]}`)
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open the session list: %v", err)
	}
	h.tt.Frame()
	longPressElement(t, h.tt, "Session Wire test")
	h.tt.Frame()
	if err := h.tt.Click("View files"); err != nil {
		t.Fatalf("tap View files: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("main.go") && tt.HasText("Wire test")
	}, "the session's files tab to show")
	if !strings.Contains(h.m.panelTab, mobilePanelTabFiles) {
		t.Errorf("panelTab = %q, want files", h.m.panelTab)
	}
}
