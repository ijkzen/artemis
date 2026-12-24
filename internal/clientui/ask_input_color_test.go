package clientui_test

import (
	"fmt"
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
			img := tt.Image()
			wantPixels, accentPixels := 0, 0
			for y := int(in.Bounds.Y) + 3; y < int(in.Bounds.Y+in.Bounds.H)-3; y++ {
				for x := int(in.Bounds.X) + 3; x < int(in.Bounds.X+in.Bounds.W)-3; x++ {
					r, g, b, _ := img.At(x, y).RGBA()
					if nearRGB(r>>8, g>>8, b>>8, theme.Text, 25) {
						wantPixels++
					}
					if nearRGB(r>>8, g>>8, b>>8, theme.AccentText, 10) {
						accentPixels++
					}
				}
			}
			// The input's own fill can itself be AccentText-colored (light
			// mode's white InputSurface equals AccentText), so only count
			// AccentText pixels as glyph ink when they differ from the fill.
			fill := clientui.InputSurface(theme)
			accentDiffersFromFill := !nearRGB(uint32(fill.R), uint32(fill.G), uint32(fill.B), theme.AccentText, 10)
			if wantPixels < 100 || (accentDiffersFromFill && accentPixels > 0) {
				t.Errorf("dark=%v %s: input glyphs want theme text %v, got %d near-text and %d near-accent pixels (accent %v)",
					dark, f.name, fmtColor(theme.Text), wantPixels, accentPixels, fmtColor(theme.AccentText))
			}
		}
	}
}

func nearRGB(r, g, b uint32, want ui.Color, tol uint32) bool {
	wr, wg, wb := uint32(want.R), uint32(want.G), uint32(want.B)
	d := func(a, b uint32) uint32 {
		if a > b {
			return a - b
		}
		return b - a
	}
	return d(r, wr) <= tol && d(g, wg) <= tol && d(b, wb) <= tol
}

func fmtColor(c ui.Color) string {
	return fmt.Sprintf("#%02x%02x%02x", uint8(c.R), uint8(c.G), uint8(c.B))
}
