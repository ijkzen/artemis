package ui

import (
	"image"
	"image/color"
	"testing"

	"github.com/egoist/mygo/ui"
)

// A composer image thumbnail must stay inside its 48×48 chip's border and
// rounded corners: the reference chip is overflow-hidden rounded-lg with a
// size-full object-cover image and the border ring on top (attachments.tsx:110-115,
// ConversationComposer.tsx:2412). Painting the 48×48 image unclipped over the
// 1px border spills red past the chip's right edge.
func TestComposerImageThumbStaysInsideChipBorderAndRadius(t *testing.T) {
	h := newDesktopHarness(t)
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{R: 255, A: 255})
		}
	}
	thumb := ui.NewBitmap(img)
	tt := attachDraftChips(t, h, []AttachedFile{{Name: "red.png", Thumb: thumb}})
	chip, ok := tt.AccessByRole(ui.RoleButton, "Open image preview")
	if !ok {
		t.Fatal("image chip button is missing")
	}
	if chip.Bounds.W != 48 || chip.Bounds.H != 48 {
		t.Fatalf("image chip bounds = %+v, want 48×48", chip.Bounds)
	}
	isPureRed := func(x, y int) bool {
		r, g, b, _ := tt.Image().At(x, y).RGBA()
		return r>>8 > 200 && g>>8 < 40 && b>>8 < 40
	}
	b := chip.Bounds
	// Every pixel outside the chip's right and bottom edges, and the
	// pixels on its border ring, must not be the thumbnail's red.
	for y := int(b.Y) - 2; y <= int(b.Y+b.H)+2; y++ {
		for _, x := range []int{int(b.X + b.W - 0.4), int(b.X+b.W) + 1} {
			if isPureRed(x, y) {
				t.Fatalf("thumbnail paints over or past the chip's right edge at (%d, %d)", x, y)
			}
		}
	}
	// The top-left corner outside the 8px radius must stay background, not image.
	if isPureRed(int(b.X)+1, int(b.Y)+1) {
		t.Fatalf("thumbnail escapes the chip's rounded top-left corner at (%d, %d)", int(b.X)+1, int(b.Y)+1)
	}
	// The interior is still the picture.
	if !isPureRed(int(b.X+b.W/2), int(b.Y+b.H/2)) {
		t.Fatalf("chip center is not the thumbnail")
	}
}

// Composer attachment rows wrap onto multiple lines within the input well
// (reference: ConversationComposer.tsx attachments row `flex max-w-full
// flex-wrap gap-2`) instead of squeezing or overflowing past the well's right
// edge when a draft carries the maximum 10 image attachments.
func TestComposerImageThumbsWrapInsideWell(t *testing.T) {
	h := newDesktopHarness(t)
	thumb := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 64, 64)))
	files := make([]AttachedFile, 10)
	for i := range files {
		files[i] = AttachedFile{Name: "red.png", Thumb: thumb}
	}
	tt := attachDraftChips(t, h, files)
	tt.SetSize(800, 700)
	tt.Frame()

	editor, ok := tt.AccessByRole(ui.RoleTextField, "Message the agent…")
	if !ok {
		t.Fatal("composer editor is missing")
	}
	wellInnerRight := editor.Bounds.X + editor.Bounds.W
	var chips []ui.Rect
	rows := map[float32]bool{}
	for _, n := range tt.AccessAll() {
		if n.Role == ui.RoleButton && n.Name == "Open image preview" {
			chips = append(chips, n.Bounds)
			rows[n.Bounds.Y] = true
		}
	}
	if len(chips) != len(files) {
		t.Fatalf("rendered %d image chips, want %d", len(chips), len(files))
	}
	if len(rows) < 2 {
		t.Errorf("10 image chips stayed on %d row(s), want wrapping onto multiple rows", len(rows))
	}
	for i, r := range chips {
		if r.W != 48 || r.H != 48 {
			t.Errorf("chip %d size = %v×%v, want unshrunk 48×48", i, r.W, r.H)
		}
		if r.X+r.W > wellInnerRight+0.5 {
			t.Errorf("chip %d right edge %.1f overflows the well's inner right edge %.1f", i, r.X+r.W, wellInnerRight)
		}
	}
}
