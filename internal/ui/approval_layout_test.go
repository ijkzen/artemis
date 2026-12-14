package ui

import (
	"fmt"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The approval dock's geometry is the reference's measured card: option
// rows four apart with 12-DIP edge insets, a 20-DIP index column, and the
// title-to-reason block breathing sixteen.
func TestApprovalDockRowsGeometry(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the approval dock")
	tt := h.tt

	allow := layoutRect(t, tt, ui.RoleOption, "Allow")
	always := layoutRect(t, tt, ui.RoleOption, "Always allow")
	deny := layoutRect(t, tt, ui.RoleOption, "Deny")
	feedback := layoutRect(t, tt, ui.RoleOption, "Optional feedback for the model when denying")
	requireGap(t, "option row gap", allow, always, clientui.ApprovalRowGap)
	requireGap(t, "deny row gap", always, deny, clientui.ApprovalRowGap)
	requireGap(t, "feedback row gap", deny, feedback, clientui.ApprovalRowGap)

	one := layoutRect(t, tt, ui.RoleText, "1.")
	requireNear(t, "row edge inset", one.X-allow.X, clientui.ApprovalRowInsetX)
	// The description sits inline beside the label, one row-inset down from
	// the row's top edge.
	description := layoutRect(t, tt, ui.RoleText, "Allow only this time")
	requireNear(t, "row top inset", description.Y-allow.Y, clientui.ApprovalRowInsetY)

	title := layoutRect(t, tt, ui.RoleText, "Permission required")
	reason := layoutRect(t, tt, ui.RoleText, "The scanner could not reduce the compound command.")
	requireGap(t, "title to reason", title, reason, clientui.ApprovalSectionGap)

	// The card is the opaque input surface, not the page's translucent
	// layer: a pixel two DIP inside the card's left edge reads near-white
	// against the #f8f8f8 page (the ui-fidelity surface-mode failure).
	img := tt.Image()
	if img == nil {
		t.Fatalf("the tester rendered no image")
	}
	r, _, _, _ := img.At(int(title.X-clientui.ApprovalCardPadding+2), int(title.Y-2)).RGBA()
	if r < 0xfb00 {
		t.Errorf("the card's fill is not the opaque input surface: red channel %d", r>>8)
	}
}

// The command preview clips at three mono lines until the toggle expands
// it, and the toggle only exists when the command overflows: the
// reference's 3lh/10lh viewport.
func TestApprovalDockCommandClip(t *testing.T) {
	// A one-line command carries no toggle.
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the one-line dock")
	if h.tt.HasText("Show full command") {
		t.Errorf("a one-line command offers the toggle: %q", h.tt.Texts())
	}

	// Six lines: the collapsed text is exactly three lines tall, the toggle
	// shows, and expanding reveals the whole command.
	six := "echo one\necho two\necho three\necho four\necho five\necho six"
	long := fmt.Sprintf(`{"requests":[{
	  "id":%q,"sessionID":%q,"workspaceID":%q,"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
	  "tool":"shell","action":"shell",
	  "resources":[{"action":"shell","resource":%q,"effect":"ask"}],
	  "required":false,"reason":"default","createdAt":5}]}`,
		wireAskID, wireSession, wireWorkspace, six)
	h = newDesktopHarnessFull(t, wireSessionSync(), long, "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Show full command") },
		"the six-line dock to show")
	collapsed := layoutRect(t, h.tt, ui.RoleText, "$ "+six)
	requireNear(t, "collapsed clip", collapsed.H, 3*clientui.ApprovalCommandLineHeight)

	if err := h.tt.Click("Show full command"); err != nil {
		t.Fatalf("expand the command: %v", err)
	}
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool {
		rect, ok := h.tt.AccessByRole(ui.RoleText, "$ "+six)
		return ok && rect.Bounds.H > 5*clientui.ApprovalCommandLineHeight
	}, "the expanded command to lay out")
	if !h.tt.HasText("Collapse") {
		t.Errorf("the expanded toggle lost its label: %q", h.tt.Texts())
	}
}
