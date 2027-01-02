package mobileui

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// A long image attachment filename must stay inside the composer's well and
// leave the 44×44 remove button visible on-screen (reference: chip carries
// `max-w-full min-w-0` and its title `truncate`, ConversationComposer.tsx:2412,
// attachments.tsx:404). Without the cap the chip stretches past the well's
// right inner edge and pushes the remove button off-screen.
func TestMobileLongImageAttachmentChipStaysInsideWell(t *testing.T) {
	h := newMobileHarness(t)
	name := strings.Repeat("very-long-screenshot-name-", 6) + ".png"
	zipName := strings.Repeat("very-long-archive-name-", 6) + ".zip"
	h.m.composer.acceptAttachments([]AttachedFile{
		{Name: name, Mime: "image/png"},
		{Name: zipName, Mime: "application/zip"},
	})
	h.tt.Frame()

	editor, ok := h.tt.AccessByRole(ui.RoleTextField, "Message the agent…")
	if !ok {
		t.Fatal("composer editor is missing")
	}
	wellInnerRight := editor.Bounds.X + editor.Bounds.W

	openBtn, ok := h.tt.AccessByRole(ui.RoleButton, "Open image preview")
	if !ok {
		t.Fatal("open attachment button is missing")
	}
	if openBtn.Bounds.X+openBtn.Bounds.W > wellInnerRight+0.5 {
		t.Errorf("chip open button right edge %.1f overflows the well's inner right edge %.1f", openBtn.Bounds.X+openBtn.Bounds.W, wellInnerRight)
	}

	var removeFound bool
	for _, n := range h.tt.AccessAll() {
		if n.Role == ui.RoleButton && strings.HasPrefix(n.Name, "Remove ") && (strings.HasSuffix(n.Name, ".png") || strings.HasSuffix(n.Name, ".zip")) {
			removeFound = true
			if n.Bounds.W != 44 || n.Bounds.H != 44 {
				t.Errorf("remove button size = %v×%v, want 44×44", n.Bounds.W, n.Bounds.H)
			}
			if n.Bounds.X+n.Bounds.W > wellInnerRight+0.5 {
				t.Errorf("remove button right edge %.1f overflows the well's inner right edge %.1f (bounds %+v)", n.Bounds.X+n.Bounds.W, wellInnerRight, n.Bounds)
			}
		}
	}
	if !removeFound {
		t.Fatal("remove button is not exposed in the access tree")
	}
}
