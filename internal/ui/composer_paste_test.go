package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// tinyPNG encodes a two-by-two red image, the smallest attachment a
// thumbnail can come from.
func tinyPNG(t *testing.T) []byte {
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

// decodeTestBitmap decodes fixture bytes into a thumbnail, on the UI thread
// as bitmap work runs.
func decodeTestBitmap(t *testing.T, data []byte) *ui.Bitmap {
	t.Helper()
	bitmap, err := ui.DecodeBitmap(data)
	if err != nil {
		t.Fatalf("decode the thumbnail fixture: %v", err)
	}
	return bitmap
}

// Pasting a clipboard file list attaches them: an image decodes into a
// thumbnail, a draft keeps the local paths, and the paste is consumed.
func TestComposerPasteAttachesClipboardFiles(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	if err := tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	dir := t.TempDir()
	picture := filepath.Join(dir, "shot.png")
	notes := filepath.Join(dir, "notes.md")
	if err := os.WriteFile(picture, tinyPNG(t), 0o600); err != nil {
		t.Fatalf("write the image: %v", err)
	}
	if err := os.WriteFile(notes, []byte("hello"), 0o600); err != nil {
		t.Fatalf("write the notes: %v", err)
	}
	h.d.cfg.ClipboardFiles = func() ([]string, error) {
		return []string{picture, notes}, nil
	}

	if !h.d.pasteInto("ignored when files win") {
		t.Fatalf("the paste was not consumed")
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return len(h.d.composer.attachments) == 2
	}, "the pasted chips")
	byName := map[string]AttachedFile{}
	for _, file := range h.d.composer.attachments {
		byName[file.Name] = file
	}
	if file := byName["shot.png"]; file.Thumb == nil {
		t.Errorf("the image chip has no thumbnail")
	} else if file.Path == "" {
		t.Errorf("the draft lost the image's local path")
	}
	if file := byName["notes.md"]; file.Thumb != nil {
		t.Errorf("a text file grew a thumbnail")
	}
}

// A paste that reads as a spreadsheet stays text, even when the clipboard
// carries files: the reference prefers the spreadsheet's text.
func TestComposerPasteSpreadsheetStaysText(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.cfg.ClipboardFiles = func() ([]string, error) {
		return []string{"whatever.png"}, nil
	}
	if h.d.pasteInto("name\tcount\nx\t1") {
		t.Fatalf("a spreadsheet paste was consumed")
	}
	if len(h.d.composer.attachments) != 0 {
		t.Fatalf("a spreadsheet paste attached %+v", h.d.composer.attachments)
	}
}

// A long paste becomes one Pasted text attachment; short text inserts.
func TestComposerPasteLongTextBecomesAttachment(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	if err := tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	long := strings.Repeat("word ", longPasteThreshold/len("word ")+2)
	if !h.d.pasteInto(long) {
		t.Fatalf("the long paste was not consumed")
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return len(h.d.composer.attachments) == 1
	}, "the pasted text chip")
	file := h.d.composer.attachments[0]
	if file.Name != pastedTextName {
		t.Errorf("chip name = %q, want %q", file.Name, pastedTextName)
	}
	if file.Path == "" {
		t.Errorf("the pasted text carries no path for the draft's upload")
	}

	if h.d.pasteInto("short note") {
		t.Fatalf("a short paste was consumed")
	}
	if len(h.d.composer.attachments) != 1 {
		t.Fatalf("a short paste attached %+v", h.d.composer.attachments)
	}
}

// A drop into the window attaches to the open session: the upload leaves,
// the chip carries the reference and the image's thumbnail.
func TestComposerDropAttachesToTheSession(t *testing.T) {
	h := newDesktopHarness(t)
	path := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(path, tinyPNG(t), 0o600); err != nil {
		t.Fatalf("write the image: %v", err)
	}

	h.d.attachPaths([]string{path}, h.d.composerAttachments())
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return h.fake.postHits("/attachments") == 1 && len(h.d.composer.attachments) == 1
	}, "the dropped chip")
	file := h.d.composer.attachments[0]
	if file.Thumb == nil {
		t.Errorf("the dropped image chip has no thumbnail")
	}
	if file.Ref.AttachmentID == "" {
		t.Errorf("the dropped file landed without its upload reference")
	}
}

// The attachment limit rejects an overflowing batch with a toast and keeps
// what the composer already had.
func TestComposerAttachmentLimitToast(t *testing.T) {
	h := newComposerHarness()
	files := make([]AttachedFile, composerAttachmentLimit)
	for i := range files {
		files[i] = AttachedFile{Name: "file.md"}
	}
	h.c.acceptAttachments(files)
	tt := h.tester(t)
	tt.Frame()
	if len(h.c.attachments) != composerAttachmentLimit {
		t.Fatalf("attachments = %d, want the %d the limit allows",
			len(h.c.attachments), composerAttachmentLimit)
	}

	h.c.acceptAttachments([]AttachedFile{{Name: "one more.md"}})
	if len(h.c.attachments) != composerAttachmentLimit {
		t.Fatalf("the overflow landed: %d attachments", len(h.c.attachments))
	}
	tt.Frame()
	if !tt.HasText("You can attach up to 10 attachments") {
		t.Fatalf("the limit never said why: %q", tt.Texts())
	}
}

// A paste without a shell handler inserts as text; a handler's verdict is
// the composer's.
func TestComposerPasteSeam(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	tt.Frame()
	if h.c.onPaste("short") {
		t.Fatalf("a paste went out with no handler")
	}
	h.c.actions.Paste = func(text string) bool { return strings.HasPrefix(text, "keep") }
	if h.c.onPaste("drop me") {
		t.Fatalf("the handler's refusal was ignored")
	}
	if !h.c.onPaste("keep this") {
		t.Fatalf("the handler's verdict was ignored")
	}
}

// The attachment chips' remove badge is the reference's corner badge: a
// 14-DIP filled circle inset 2 DIP on the chip's top-right corner, the same
// treatment on the thumbnail and the file row. The old build floated the
// file row's remove beside the chip as a sibling and passed every snapshot
// glance; measuring the rendered rects pins the reference numbers instead.
// (Reference: ConversationComposer.tsx's attachment remove — right-0.5
// top-0.5 size-3.5 rounded-full bg-primary.) The chips an attachment viewer
// covers are buttons whose accessible name is their open action; the badge
// keeps the remove label for itself.
func TestAttachmentRemoveBadgeSitsOnTheChipsCorner(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.cfg.PickFiles = func() ([]AttachedFile, error) {
		return []AttachedFile{
			{Name: "notes.md"},
			{Name: "shot.png", Thumb: decodeTestBitmap(t, tinyPNG(t))},
		}, nil
	}
	tt := h.tt
	if err := tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	if err := tt.Click("Add attachment"); err != nil {
		t.Fatalf("attach the chips: %v", err)
	}
	tt.Frame()

	for _, chip := range []struct{ badge, open string }{
		{"Remove notes.md", "Open text preview"},
		{"Remove shot.png", "Open image preview"},
	} {
		badge, ok := tt.AccessByRole(ui.RoleButton, chip.badge)
		if !ok {
			t.Fatalf("the %s badge is missing: %q", chip.badge, tt.Texts())
		}
		if badge.Bounds.W != 14 || badge.Bounds.H != 14 {
			t.Errorf("%s badge = %v, want the reference's 14×14 circle", chip.badge, badge.Bounds)
		}
		box, ok := tt.AccessByRole(ui.RoleButton, chip.open)
		if !ok {
			t.Fatalf("the %s chip is missing: %q", chip.open, tt.Texts())
		}
		// The badge rides the chip's top-right corner, 2 DIP inside the
		// chip's outer edge — the reference's right-0.5 top-0.5, read
		// against my chips' 1-DIP hairline (inset 1 inside the border). A
		// floating sibling fails the right-edge inset; an in-row centered
		// badge fails the top inset.
		if gap := box.Bounds.X + box.Bounds.W - (badge.Bounds.X + badge.Bounds.W); gap != 2 {
			t.Errorf("%s badge right inset = %v, want 2 from the chip's outer edge", chip.badge, gap)
		}
		if gap := badge.Bounds.Y - box.Bounds.Y; gap != 2 {
			t.Errorf("%s badge top inset = %v, want 2 from the chip's outer edge", chip.badge, gap)
		}
	}
}
