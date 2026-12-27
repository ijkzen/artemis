package clientui_test

import (
	"fmt"
	"image"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/protocol"
)

// The free-text input on a selected ask row paints its glyphs in the
// theme's foreground (t.Text), never in AccentText: MyGo's Selected(true)
// stamps TextColor(t.AccentText) on the row, and the row's own switch only
// overrides Background afterwards, so an input without its own TextColor
// would inherit AccentText over the row's subtle surface.
func TestAskFreeTextInputsPaintForegroundWhenRowSelected(t *testing.T) {
	t.Parallel()

	type fixture struct {
		name      string
		inputName string
		build     func(c *ui.Context)
	}
	for _, dark := range []bool{true, false} {
		theme := clientui.ThemeFor(dark)
		approveOptions := clientui.ApprovalOptions(nil, protocol.PermissionRequest{ID: "per_1"})
		feedbackSel := clientui.FeedbackIndex(len(approveOptions))
		prompts := []protocol.QuestionPrompt{{
			Header:   "Choice",
			Question: "Pick one",
			Options:  []protocol.QuestionOption{{Label: "First"}},
		}}

		// Hold mutable draft state per case outside the build closure.
		approvalFeedback := ""
		approvalSel := feedbackSel
		questionCursor := 2 // questionOtherRow index 1 + 1 when there is 1 option
		questionDraft := &clientui.QuestionDraft{}
		questionDraft.Reset(1)

		fixtures := []fixture{
			{
				name:      "approval feedback",
				inputName: "Optional feedback for the model when denying",
				build: func(c *ui.Context) {
					clientui.ApprovalCard(c, protocol.PermissionRequest{ID: "per_1"}, approveOptions, clientui.ApprovalCardOptions{
						Selected: &approvalSel,
						Feedback: &approvalFeedback,
					})
				},
			},
			{
				name:      "question custom answer",
				inputName: "Your own answer",
				build: func(c *ui.Context) {
					clientui.QuestionCard(c, prompts, clientui.QuestionCardOptions{
						Draft:  questionDraft,
						Cursor: &questionCursor,
					})
				},
			},
		}

		for _, f := range fixtures {
			tt := ui.NewTesterWith(func(c *ui.Context) {
				c.SetTheme(theme)
				ui.Box(c).Fill().Background(theme.Background)
				f.build(c)
			}, 560, 700, ui.TesterOptions{Dark: dark})

			var in ui.AccessInfo
			found := false
			for _, row := range tt.AccessAll() {
				if row.Role == ui.RoleTextField && row.Name == f.inputName {
					in, found = row, true
					break
				}
			}
			if !found {
				t.Fatalf("dark=%v %s: text field %q missing from accessibility tree", dark, f.name, f.inputName)
			}
			tt.ClickAt(in.Bounds.X+8, in.Bounds.Y+in.Bounds.H/2)
			tt.Type("MMMMMMMM")
			tt.Frame()
			tt.Key(0, ui.KeyEnd)
			tt.Frame()

			// Re-read bounds after typing in case layout settled.
			for _, row := range tt.AccessAll() {
				if row.Role == ui.RoleTextField && row.Name == f.inputName {
					in = row
				}
			}
			// Classify the glyph ink by how it blends out of the input's own
			// background: every ink pixel lies on the background-to-text
			// segment when the foreground is right, and on the
			// background-to-AccentText segment when Selected(true) wins.
			// Counting only exact near-Text pixels is rasterizer-dependent —
			// Windows ClearType and Linux subpixel antialiasing leave few
			// pixels whose three channels all land on the solid glyph color —
			// so projection onto the two colour segments keeps the color
			// assertion exact while tolerating platform glyph coverage.
			img := tt.Image()
			ink := measureInk(img, in.Bounds, rgbOf(theme.Text), rgbOf(theme.AccentText))
			const (
				// Eight typed glyphs cover far more than this; a missing
				// string or a placeholder (whose ink peaks well below full
				// foreground coverage) falls short.
				minInkCoverage  = 24.0
				minPeakCoverage = 0.75
			)
			if ink.text < minInkCoverage || ink.peakText < minPeakCoverage || ink.accent > 0.5 {
				t.Errorf("dark=%v %s: input glyphs want theme text %v, got coverage %.1f (peak %.2f) toward text and %.1f toward accent %v",
					dark, f.name, fmtColor(theme.Text), ink.text, ink.peakText, ink.accent, fmtColor(theme.AccentText))
			}
		}
	}
}

type rgb8 struct{ r, g, b float64 }

func rgbOf(c ui.Color) rgb8 { return rgb8{float64(c.R), float64(c.G), float64(c.B)} }

func rgbAt(img image.Image, x, y int) rgb8 {
	r, g, b, _ := img.At(x, y).RGBA()
	return rgb8{float64(r >> 8), float64(g >> 8), float64(b >> 8)}
}

type inkCoverage struct {
	text     float64 // summed coverage of pixels on the background-to-text segment
	accent   float64 // summed coverage of pixels on the background-to-AccentText segment
	peakText float64 // strongest single pixel's coverage on the text segment
}

// measureInk projects every changed pixel inside bounds (excluding a 3-DIP
// edge margin) onto the background-to-text and background-to-AccentText RGB
// segments, and reports how much glyph ink falls on each. The background is
// the modal pixel in that region, so the check works over the row's surface
// and the input's opaque fill alike.
func measureInk(img image.Image, bounds ui.Rect, text, accent rgb8) inkCoverage {
	x0, x1 := int(bounds.X)+3, int(bounds.X+bounds.W)-3
	y0, y1 := int(bounds.Y)+3, int(bounds.Y+bounds.H)-3
	counts := map[rgb8]int{}
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			counts[rgbAt(img, x, y)]++
		}
	}
	bg, best := rgb8{}, 0
	for c, n := range counts {
		if n > best {
			bg, best = c, n
		}
	}
	var out inkCoverage
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			p := rgbAt(img, x, y)
			if dist2(p, bg) < 1 {
				continue
			}
			tc, td := segmentProjection(p, bg, text)
			ac, ad := segmentProjection(p, bg, accent)
			if td <= ad {
				out.text += tc
				if tc > out.peakText {
					out.peakText = tc
				}
			} else {
				out.accent += ac
			}
		}
	}
	return out
}

// segmentProjection returns how far along the a→b segment p's orthogonal
// projection lies (0 at a, 1 at b) and its squared distance from the segment.
func segmentProjection(p, a, b rgb8) (coverage, distance float64) {
	d := rgb8{b.r - a.r, b.g - a.g, b.b - a.b}
	l2 := d.r*d.r + d.g*d.g + d.b*d.b
	if l2 == 0 {
		return 0, dist2(p, a)
	}
	t := ((p.r-a.r)*d.r + (p.g-a.g)*d.g + (p.b-a.b)*d.b) / l2
	t = min(max(t, 0), 1)
	q := rgb8{a.r + t*d.r, a.g + t*d.g, a.b + t*d.b}
	return t, dist2(p, q)
}

func dist2(a, b rgb8) float64 {
	dr, dg, db := a.r-b.r, a.g-b.g, a.b-b.b
	return dr*dr + dg*dg + db*db
}

func fmtColor(c ui.Color) string {
	return fmt.Sprintf("#%02x%02x%02x", uint8(c.R), uint8(c.G), uint8(c.B))
}
