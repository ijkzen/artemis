package mobileui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// overlaySettle advances past an overlay's enter or exit motion (the
// longest is the 200ms bottom sheet) and the frame it asks for.
func overlaySettle(tt *ui.Tester) {
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
}

// mobileSheetButton finds a button inside the open sheet's dialog, where a
// page button behind the scrim may share the same accessible label.
func mobileSheetButton(t *testing.T, tt *ui.Tester, label string) ui.AccessInfo {
	t.Helper()
	dialog, ok := tt.AccessByRole(ui.RoleDialog, "")
	if !ok {
		t.Fatalf("no dialog is open while looking for %q", label)
	}
	for _, info := range tt.AccessAll() {
		if info.Role != ui.RoleButton || info.Name != label {
			continue
		}
		cx := info.Bounds.X + info.Bounds.W/2
		cy := info.Bounds.Y + info.Bounds.H/2
		if cx >= dialog.Bounds.X && cx <= dialog.Bounds.X+dialog.Bounds.W &&
			cy >= dialog.Bounds.Y && cy <= dialog.Bounds.Y+dialog.Bounds.H {
			return info
		}
	}
	t.Fatalf("the sheet %q has no button %q: %q", dialog.Name, label, tt.Texts())
	return ui.AccessInfo{}
}

func clickMobileSheetButton(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	info := mobileSheetButton(t, tt, label)
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
}

// longPressElement holds a finger on the named element past the 500 ms
// long-press threshold and settles the action sheet it opens (LIST-05).
func longPressElement(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	el, ok := tt.Access(label)
	if !ok {
		t.Fatalf("long-press target %q missing: %q", label, tt.Texts())
	}
	cx, cy := el.Bounds.X+el.Bounds.W/2, el.Bounds.Y+el.Bounds.H/2
	tt.FingerDown(cx, cy)
	tt.Advance(600 * time.Millisecond)
	tt.Frame()
	tt.FingerUp(cx, cy)
	overlaySettle(tt)
}
