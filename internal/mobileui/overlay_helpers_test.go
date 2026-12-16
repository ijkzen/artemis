package mobileui

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// overlaySettle advances past an overlay's enter or exit motion (the
// longest is the 200ms bottom sheet) and the frame it asks for.
func overlaySettle(tt *ui.Tester) {
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
}
