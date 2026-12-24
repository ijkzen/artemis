package mobileui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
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
