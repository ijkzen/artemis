package ui

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The workspace file preview tab must syntax-highlight source files: Go
// keywords, strings, and types paint in the editor theme's token colors,
// not the single monochrome body text color.
func TestWorkspaceFileTabRendersSyntaxHighlightedCode(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	src := "package demo\n\nfunc greet(name string) string {\n\t// a comment line\n\tmsg := \"hello, \" + name\n\treturn msg\n}\n"
	raw, err := json.Marshal(map[string]any{"path": "demo.go", "size": len(src), "text": src})
	if err != nil {
		t.Fatal(err)
	}
	h.fake.setFileContent("demo.go", "", string(raw))
	h.d.openTranscriptFilePreview("demo.go")

	awaitPanel(t, h, func(tt *ui.Tester) bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		for _, tab := range h.d.paneFiles {
			if tab.loaded {
				return true
			}
		}
		return false
	}, "the demo.go preview tab to finish loading")
	// Settle the pane's open-width animation so the full preview width and
	// all sample lines are laid out at their resting positions.
	for i := 0; i < 6; i++ {
		tt.Advance(time.Second)
		tt.Frame()
	}

	pane, ok := tt.Access("Side pane")
	if !ok {
		t.Fatalf("side pane card missing")
	}
	img := tt.Image()

	matchTheme := func(ct *editor.Theme) bool {
		targets := []ui.Color{
			ct.TokenColor(editor.TokenKeyword),
			ct.TokenColor(editor.TokenString),
			ct.TokenColor(editor.TokenFunction),
		}
		hits := make([]int, len(targets))
		for y := int(pane.Bounds.Y + 45); y < int(pane.Bounds.Y+pane.Bounds.H-8); y++ {
			for x := int(pane.Bounds.X + 8); x < int(pane.Bounds.X+pane.Bounds.W-8); x++ {
				r, g, b, _ := img.At(x, y).RGBA()
				r8, g8, b8 := int(r>>8), int(g>>8), int(b>>8)
				for ti, tc := range targets {
					tr, tg, tb := int(tc.R), int(tc.G), int(tc.B)
					diff := absInt(r8-tr) + absInt(g8-tg) + absInt(b8-tb)
					if diff < 36 {
						hits[ti]++
					}
				}
			}
		}
		// At least two different token kinds must show colored glyph pixels.
		kinds := 0
		for _, n := range hits {
			if n >= 8 {
				kinds++
			}
		}
		t.Logf("syntax token color pixel hits = %v (pane=%+v)", hits, pane.Bounds)
		return kinds >= 2
	}
	if !matchTheme(editor.DefaultTheme(clientui.ThemeFor(true))) &&
		!matchTheme(editor.DefaultTheme(clientui.ThemeFor(false))) {
		t.Fatal("file preview body paints no syntax token colors — code is monochrome")
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
