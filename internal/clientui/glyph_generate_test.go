package clientui

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestGeneratePromptGlyphs renders each token glyph once at 2× and writes
// the four theme-colored PNGs the prompt tokens embed. Run with
// ARTEMIS_GLYPH_DIR set to the output directory; it skips otherwise.
// The coverage mask comes from a black render on white, so any theme color
// recomposes exactly.
func TestGeneratePromptGlyphs(t *testing.T) {
	dir := os.Getenv("ARTEMIS_GLYPH_DIR")
	if dir == "" {
		t.Skip("set ARTEMIS_GLYPH_DIR to write the glyph bitmaps")
	}
	const side = 32 // 2× of the 16 DIP glyph
	for _, kind := range []PromptTokenKind{PromptSkillToken, PromptCommandToken} {
		var coverage []byte
		tt := ui.NewTester(func(c *ui.Context) {
			c.SetTheme(ThemeFor(false))
			ui.Box(c).Size(side, side).Background(ui.Hex("#ffffff")).
				Draw(func(p *ui.Painter, r ui.Rect) {
					scale := float32(side) / 24
					p.Transform(ui.Scaling(scale, scale), r.X, r.Y, func() {
						for _, path := range promptGlyphPaths[kind] {
							p.StrokePath(path, 1.5, ui.RGB(0, 0, 0))
						}
					})
				})
		}, side, side)
		tt.Frame()
		img := tt.Image()
		coverage = make([]byte, side*side)
		for y := 0; y < side; y++ {
			for x := 0; x < side; x++ {
				r, g, b, _ := img.At(x, y).RGBA()
				coverage[y*side+x] = 255 - uint8((r+g+b)/3>>8)
			}
		}
		for _, dark := range []bool{false, true} {
			color := PromptTokenColor(kind, ThemeFor(dark))
			out := image.NewNRGBA(image.Rect(0, 0, side, side))
			tr, tg, tb := color.R, color.G, color.B
			t.Logf("kind=%v dark=%v color=%v fields=(%d,%d,%d)", kind, dark, color, tr, tg, tb)
			for y := 0; y < side; y++ {
				for x := 0; x < side; x++ {
					i := out.PixOffset(x, y)
					out.Pix[i] = tr
					out.Pix[i+1] = tg
					out.Pix[i+2] = tb
					out.Pix[i+3] = coverage[y*side+x]
				}
			}
			for y := 0; y < side; y++ {
				for x := 0; x < side; x++ {
					i := out.PixOffset(x, y)
					if a := out.Pix[i+3]; a != 0 {
						if out.Pix[i] != tr || out.Pix[i+1] != tg || out.Pix[i+2] != tb {
							t.Fatalf("in-memory (%d,%d) = (%d,%d,%d,%d)", x, y,
								out.Pix[i], out.Pix[i+1], out.Pix[i+2], a)
						}
					}
				}
			}
			f, err := os.Create(filepath.Join(dir, glyphFile(kind, dark)))
			if err != nil {
				t.Fatal(err)
			}
			if err := png.Encode(f, out); err != nil {
				_ = f.Close()
				t.Fatal(err)
			}
			_ = f.Close()
			// Read it back: every pixel with alpha keeps the color.
			data, err := os.ReadFile(filepath.Join(dir, glyphFile(kind, dark)))
			if err != nil {
				t.Fatal(err)
			}
			back, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			n, ok := back.(*image.NRGBA)
			if !ok {
				t.Fatalf("%s: decoded %T, want NRGBA", glyphFile(kind, dark), back)
			}
			for y := 0; y < side; y++ {
				for x := 0; x < side; x++ {
					c := n.NRGBAAt(x, y)
					if c.A != 0 && (c.R != tr || c.G != tg || c.B != tb) {
						t.Fatalf("%s: pixel (%d,%d) = (%d,%d,%d,%d), want the token color",
							glyphFile(kind, dark), x, y, c.R, c.G, c.B, c.A)
					}
				}
			}
		}
	}
}
