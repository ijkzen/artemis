package mobileui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// awaitApproval frames until want holds, then settles the card's entrance
// motion: the tap that follows must land on the resting layout, not a frame
// of the slide, where a row can still sit outside the window.
func awaitApproval(t *testing.T, h *mobileHarness, want func(*ui.Tester) bool, describe string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		if want(h.tt) {
			overlaySettle(h.tt)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("never %s: %q", describe, h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}
