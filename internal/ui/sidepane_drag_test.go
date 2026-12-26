package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// A real pointer drag delivers many moves across several frames while the
// button stays pressed. The split's divider must stay mounted and keep
// tracking every move until Release — not be swapped out after the first frame.
func TestSidePaneContinuousDragAcrossFramesIsNotInterrupted(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	h.d.paneOpen = true
	h.d.openPaneWith(paneTabFiles)
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.Access("Divider")
		return ok
	}, "the rest split to mount")
	// Let the open-width animation come fully to rest before pressing.
	for i := 0; i < 5; i++ {
		tt.Advance(time.Second)
		tt.Frame()
	}
	divider, ok := tt.Access("Divider")
	if !ok {
		t.Fatalf("divider missing before drag")
	}
	before := h.d.panePercent
	x := divider.Bounds.X + divider.Bounds.W/2
	y := divider.Bounds.Y + divider.Bounds.H/2
	tt.Press(x, y)
	tt.Frame()

	pcts := []float32{h.d.panePercent}
	divAlive := 0
	moves := 6
	for i := 1; i <= moves; i++ {
		tt.Move(x-float32(i)*25, y)
		tt.Advance(16 * time.Millisecond)
		tt.Frame()
		pcts = append(pcts, h.d.panePercent)
		if _, ok := tt.Access("Divider"); ok {
			divAlive++
		}
	}
	tt.Release(x-float32(moves)*25, y)
	tt.Frame()

	t.Logf("panePercent steps: %v (before=%v), divider alive on %d/%d intermediate frames", pcts, before, divAlive, moves)
	for i := 1; i < len(pcts); i++ {
		if pcts[i] <= pcts[i-1] {
			t.Fatalf("drag stalled at step %d: panePercent stopped growing (%v), so moves after the interruption were lost", i, pcts)
		}
	}
	if divAlive != moves {
		t.Fatalf("split divider unmounted mid-drag on %d/%d frames", moves-divAlive, moves)
	}
}
