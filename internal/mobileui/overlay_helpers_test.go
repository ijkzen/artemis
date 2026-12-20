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
