package mobileui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"net/http"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// awaitMobile polls a tester condition, running frames, until it holds or
// the budget ends: an attachment's fetch lands on the main thread a beat
// after its tap.
func awaitMobile(t *testing.T, tt *ui.Tester, want func(*ui.Tester) bool, describe string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Advance(10 * time.Millisecond)
		tt.Frame()
		if want(tt) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("never waited for %s: %q", describe, tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// attachMobileChips builds a harness whose picker injects files, then taps
// the composer's attach action, leaving the chips on the session's
// composer.
func attachMobileChips(t *testing.T, files []AttachedFile) (*mobileHarness, *ui.Tester) {
	t.Helper()
	h := newMobileHarnessConfig(t, wireSessionSync(), "", MobileConfig{
		PickFiles: func() ([]AttachedFile, error) {
			return files, nil
		},
	})
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Add attachment"); err != nil {
		t.Fatalf("attach is not clickable: %v", err)
	}
	tt.Frame()
	return h, tt
}

// A text chip opens an attachment tab in the context panel alongside the
// base tabs; closing that tab removes its text while the chip stays.
func TestMobileTextChipTapOpensThePreviewDialog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(path, []byte("# hello\nbody"), 0o600); err != nil {
		t.Fatalf("write the attachment: %v", err)
	}
	_, tt := attachMobileChips(t, []AttachedFile{{Name: "notes.md", Path: path}})
	if err := tt.Click("Open text preview"); err != nil {
		t.Fatalf("open the preview: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("notes.md") && tt.HasText("# hello")
	}, "the panel tab's text to load")
	overlaySettle(tt)
	if err := tt.Click("Close"); err != nil {
		t.Fatalf("close the attachment tab: %v", err)
	}
	tt.Frame()
	if tt.HasText("# hello") {
		t.Fatalf("closing the tab left its preview on screen: %q", tt.Texts())
	}
	if !tt.HasText("Open text preview") {
		t.Fatalf("the chip was lost with its tab: %q", tt.Texts())
	}
}

// A picture chip opens the same fullscreen lightbox the desktop opens,
// fed by the attachment's local file on a draft-less tap.
func TestMobileImageChipTapOpensTheLightbox(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(path, tinyPNGBytes(t), 0o600); err != nil {
		t.Fatalf("write the attachment: %v", err)
	}
	_, tt := attachMobileChips(t, []AttachedFile{{Name: "shot.png", Path: path}})
	if err := tt.Click("Open image preview"); err != nil {
		t.Fatalf("open the lightbox: %v", err)
	}
	// The picture itself, not the chip's text behind the modal: the
	// fetched image renders as a RoleImage with real bounds.
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		picture, ok := tt.AccessByRole(ui.RoleImage, "shot.png")
		return ok && picture.Bounds.W > 0 && picture.Bounds.H > 0
	}, "the fetched picture to decode")

	// Esc closes, as the desktop's does.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleButton, "Close"); ok {
		t.Fatalf("Escape never closed the lightbox")
	}
}

func TestMobileUnavailableAttachmentSaysSo(t *testing.T) {
	_, tt := attachMobileChips(t, []AttachedFile{{
		Name: "gone.png",
		Ref:  clientcore.AttachmentRef{AttachmentID: "att_gone"},
	}})
	if err := tt.Click("Open image preview"); err != nil {
		t.Fatalf("open the lightbox: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("This attachment is no longer available to preview.")
	}, "the unavailable note to show")
}

// tinyPNGBytes is the suite's minimal 2×2 PNG as raw bytes.
func tinyPNGBytes(t *testing.T) []byte {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, 2, 2))
	red := color.RGBA{R: 0xd0, A: 0xff}
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			picture.Set(x, y, red)
		}
	}
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, picture); err != nil {
		t.Fatalf("encode the thumbnail fixture: %v", err)
	}
	return buffer.Bytes()
}

// A stored attachment's preview carries the delete action: the server's
// removal closes the dialog, and the DELETE reached the attachment's route.
func TestMobileAttachmentDialogDeletesTheStoredAttachment(t *testing.T) {
	h := newMobileHarness(t)
	const id = "att_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	h.fake.setRoute("DELETE", "/api/v1/attachments/"+id, http.StatusNoContent, "")
	tt := h.tt
	tt.Frame()
	h.m.openTextDialog(attachmentRef{name: "notes.md", mime: "text/markdown", id: id})
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("notes.md")
	}, "the preview dialog")
	if err := tt.Click("Delete the attachment"); err != nil {
		t.Fatalf("the delete action is not clickable: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return !tt.HasText("notes.md")
	}, "the dialog to close")
	if h.fake.deleteHits("/api/v1/attachments/"+id) != 1 {
		t.Errorf("the delete endpoint never took the call")
	}
}
