package clientui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/audit"
)

// A clickable file chip inside a tool summary is its own accessible button:
// hovering it underlines the leaf name, clicking it opens the path without
// toggling the tool disclosure, and clicking the verb still toggles the fold.
func TestTranscriptFileLinkHoverOpensWithoutFolding(t *testing.T) {
	openFlags := map[string]*bool{}
	opened := ""
	card := &ToolCard{Family: ToolRead, Tool: "read", Path: "src/main.go", Output: "package main\n"}
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(ThemeFor(false))
		transcriptToolRow(c, TranscriptRow{ID: "r1", Kind: TranscriptTool, Card: card}, TranscriptOptions{
			Open: func(key string, def bool) *bool {
				if p, ok := openFlags[key]; ok {
					return p
				}
				v := def
				openFlags[key] = &v
				return &v
			},
			OnOpenFile: func(p string) { opened = p },
		})
	}, 500, 160)
	tt.Frame()

	chip, ok := tt.AccessByRole(ui.RoleButton, "Open src/main.go")
	if !ok {
		t.Fatalf("file chip is missing from the a11y tree: %+v", tt.AccessAll())
	}
	if chip.Bounds.H < 24 {
		t.Fatalf("chip height = %.1f, want >= 24", chip.Bounds.H)
	}
	bg := tt.Image().At(int(chip.Bounds.X)+2, int(chip.Bounds.Y)+2)

	darkPerRow := func() map[int]int {
		rows := map[int]int{}
		img := tt.Image()
		for y := int(chip.Bounds.Y); y < int(chip.Bounds.Y+chip.Bounds.H); y++ {
			n := 0
			for x := int(chip.Bounds.X); x < int(chip.Bounds.X+chip.Bounds.W); x++ {
				r, g, _, _ := img.At(x, y).RGBA()
				br, bgG, _, _ := bg.RGBA()
				if r>>8 < br>>8-20 || g>>8 < bgG>>8-20 {
					n++
				}
			}
			rows[y] = n
		}
		return rows
	}
	before := darkPerRow()
	tt.Move(chip.Bounds.X+chip.Bounds.W/2, chip.Bounds.Y+chip.Bounds.H/2)
	tt.Frame()
	after := darkPerRow()
	underlineRow := 0
	underlineGain := 0
	for y, n := range after {
		if gain := n - before[y]; gain > underlineGain {
			underlineGain = gain
			underlineRow = y
		}
	}
	if underlineGain < 20 || underlineRow <= int(chip.Bounds.Y+chip.Bounds.H/2) {
		t.Fatalf("hover produced no underline in the lower half of the chip: gain=%d row=%d before=%v after=%v", underlineGain, underlineRow, before, after)
	}

	tt.ClickAt(chip.Bounds.X+chip.Bounds.W/2, chip.Bounds.Y+chip.Bounds.H/2)
	tt.Frame()
	if opened != "src/main.go" {
		t.Fatalf("opened = %q, want src/main.go", opened)
	}
	if openFlags["tool:r1"] != nil && *openFlags["tool:r1"] {
		t.Fatal("clicking the file chip toggled the tool disclosure")
	}

	// Clicking the verb (left of the chip) still folds/unfolds the tool row.
	tt.ClickAt(chip.Bounds.X-30, chip.Bounds.Y+chip.Bounds.H/2)
	tt.Frame()
	if openFlags["tool:r1"] == nil || !*openFlags["tool:r1"] {
		t.Fatal("clicking the tool verb did not toggle the disclosure")
	}
}

// Read / Write / Edit all expose the clickable chip, touch density keeps a
// 44-DIP hit side, and neither density trips the rendered-frame audit.
func TestTranscriptFileLinksAcrossFamiliesPassAudit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		family  ToolFamily
		density Density
		minSide float32
	}{
		{"read-compact", ToolRead, DensityCompact, 24},
		{"write-compact", ToolWrite, DensityCompact, 24},
		{"edit-compact", ToolEdit, DensityCompact, 24},
		{"read-touch", ToolRead, DensityComfortable, 44},
		{"write-touch", ToolWrite, DensityComfortable, 44},
		{"edit-touch", ToolEdit, DensityComfortable, 44},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opened := ""
			card := &ToolCard{Family: tc.family, Path: "pkg/file.go"}
			tt := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(ThemeFor(false))
				ui.Column(c).Padding(8).Children(func() {
					transcriptToolRow(c, TranscriptRow{ID: "r1", Kind: TranscriptTool, Card: card}, TranscriptOptions{
						Density:    tc.density,
						OnOpenFile: func(p string) { opened = p },
					})
				})
			}, 600, 120)
			tt.Frame()
			chip, ok := tt.AccessByRole(ui.RoleButton, "Open pkg/file.go")
			if !ok {
				t.Fatalf("file chip missing in a11y tree: %+v", tt.AccessAll())
			}
			if chip.Bounds.H+0.5 < tc.minSide {
				t.Fatalf("chip height %.1f below touch floor %.0f", chip.Bounds.H, tc.minSide)
			}
			issues := audit.Audit(tt.AccessAll(), audit.Options{
				Fixture: tc.name, WindowW: 600, WindowH: 120, MinHitSide: tc.minSide,
			})
			for _, is := range issues {
				if !is.Waived {
					t.Errorf("audit issue: %+v", is)
				}
			}
			tt.ClickAt(chip.Bounds.X+chip.Bounds.W/2, chip.Bounds.Y+chip.Bounds.H/2)
			if opened != "pkg/file.go" {
				t.Fatalf("chip click opened %q, want pkg/file.go", opened)
			}
		})
	}
}
