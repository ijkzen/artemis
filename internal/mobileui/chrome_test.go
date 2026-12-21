package mobileui

import (
	"image/color"
	"math"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The session page's header is the desktop WorkspaceHeader's compact band:
// 48 DIP tall, the title at 14 / 600 reading from the back action, the
// review action in the band, and no status or model line — the
// transcript's Working row and the session list's rows carry the state
// (SHELL-01). The other pages keep the mobile page-title role at the
// content's 16-DIP left margin (DESIGN.md §3.1 TYP-10, §4.1 SPC-03).
func TestMobilePageTitleBarAlignsWithContentEdge(t *testing.T) {
	h := newMobileHarness(t)
	for _, width := range []int{320, 390} {
		h.tt.SetSize(width, 844)
		h.tt.Frame()

		title, ok := h.tt.AccessByRole(ui.RoleText, "Wire test")
		if !ok {
			t.Fatalf("%d: session title missing: %q", width, h.tt.Texts())
		}
		if title.Bounds.Y+title.Bounds.H > 48 {
			t.Errorf("%d: title %+v sits below the 48-DIP header band", width, title.Bounds)
		}
		if title.Bounds.H > 24 {
			t.Errorf("%d: title height %.1f, want the compact 14/600 read", width, title.Bounds.H)
		}
		if h.tt.HasText("Running") {
			t.Errorf("%d: the header carries the session status the transcript's Working row owns: %q",
				width, h.tt.Texts())
		}
		if h.tt.HasText("openai/gpt-test") {
			t.Errorf("%d: the header carries the model the composer's chip owns: %q",
				width, h.tt.Texts())
		}
		back, ok := h.tt.AccessByRole(ui.RoleButton, "Back")
		if !ok {
			t.Fatalf("%d: back action missing: %q", width, h.tt.Texts())
		}
		if back.Bounds.Y+back.Bounds.H > 48 {
			t.Errorf("%d: back action %+v sits below the 48-DIP header band", width, back.Bounds)
		}
		if back.Bounds.X+back.Bounds.W > title.Bounds.X {
			t.Errorf("%d: back action %+v does not lead the title %+v", width, back.Bounds, title.Bounds)
		}
		review, ok := h.tt.AccessByRole(ui.RoleButton, "Review changes")
		if !ok {
			t.Fatalf("%d: review action missing: %q", width, h.tt.Texts())
		}
		if review.Bounds.X+review.Bounds.W > float32(width)-16 {
			t.Errorf("%d: review action %+v crosses the 16-DIP right margin", width, review.Bounds)
		}

		h.m.popToWorkspaces()
		h.tt.Frame()
		if err := h.tt.Click("Workspace repo"); err != nil {
			t.Fatalf("%d: open the session list: %v", width, err)
		}
		h.tt.Frame()
		listHeading, ok := h.tt.AccessByRole(ui.RoleHeading, "repo")
		if !ok || listHeading.Bounds.X != 16 {
			t.Errorf("%d: session list title = %+v (found %v), want X = 16", width, listHeading.Bounds, ok)
		}

		if err := h.tt.Click("New session"); err != nil {
			t.Fatalf("%d: open the draft page: %v", width, err)
		}
		h.tt.Frame()
		draftHeading, ok := h.tt.AccessByRole(ui.RoleHeading, "New session")
		if !ok || draftHeading.Bounds.X != 16 {
			t.Errorf("%d: draft title = %+v (found %v), want X = 16", width, draftHeading.Bounds, ok)
		}

		h.m.popRoute()
		h.m.selectSession(wireWorkspace, wireSession)
		h.tt.Frame()
	}
}

// paintTabIcon draws the shared Lucide Settings gear in its 24×24 slot with
// a hollow hub, painted cardinal teeth and inner ring, and untouched corners
// in both themes (DESIGN.md §4.4).
func TestPaintTabIconRendersLucideGear(t *testing.T) {
	for _, dark := range []bool{false, true} {
		theme := clientui.ThemeFor(dark)
		tt := ui.NewTester(func(c *ui.Context) {
			c.SetTheme(theme)
			ui.Box(c).Size(48, 48).Background(theme.Background).Draw(func(p *ui.Painter, r ui.Rect) {
				paintTabIcon(icons.Settings)(p, ui.Rect{X: r.X + 12, Y: r.Y + 12, W: 24, H: 24}, theme.Text)
			})
		}, 48, 48)
		tt.Frame()
		img := tt.Image()
		if img == nil {
			t.Fatal("the tester rendered no image")
		}
		bgPix := img.RGBAAt(0, 0)
		for _, pt := range []struct{ dx, dy int }{
			{12, 2}, {12, 21}, // the top and bottom tooth tips
			{5, 12}, {18, 12}, // the body beside the hub
			{12, 9}, // the top of the inner ring around the hollow hub
		} {
			if d := colorDistance(img.RGBAAt(12+pt.dx, 12+pt.dy), bgPix); d < 80 {
				t.Errorf("dark=%v: gear (%d,%d) distance %.1f from background, want ink", dark, pt.dx, pt.dy, d)
			}
		}
		for _, pt := range []struct{ dx, dy int }{
			{12, 12},          // the hollow hub
			{2, 12}, {21, 12}, // the gear's indented east/west waist
			{1, 1}, {22, 1}, // the upper corners
			{1, 22}, {22, 22}, // the lower corners
			{-2, 12}, {25, 12}, // just outside the 24×24 slot
		} {
			if d := colorDistance(img.RGBAAt(12+pt.dx, 12+pt.dy), bgPix); d > 16 {
				t.Errorf("dark=%v: gear (%d,%d) distance %.1f from background, want clear surface", dark, pt.dx, pt.dy, d)
			}
		}
	}
}

// The bottom destination bar wires the shared Lucide glyphs into all three
// tabs in both platform looks and both themes: each icon band paints ink,
// and the Settings tab's center column crosses separate teeth and hub runs
// rather than a smudged block or missing glyph.
func TestMobileTabBarIconsRenderLucideGlyphs(t *testing.T) {
	defer mobile.SetLook(mobile.Automatic)
	for _, look := range []struct {
		name string
		look mobile.Look
	}{{"cupertino", mobile.Cupertino}, {"material", mobile.Material}} {
		mobile.SetLook(look.look)
		for _, dark := range []bool{false, true} {
			h := newMobileHarness(t)
			h.openWorkspacesPage()
			h.tt.SetSize(390, 844)
			h.tt.SetDark(dark)
			h.m.setTab(2)
			h.tt.Frame()

			img := h.tt.Image()
			theme := clientui.ThemeFor(dark)
			srgb := theme.Background.SRGB()
			bgPix := color.RGBA{
				R: uint8(math.Round(float64(srgb.R) * 255)),
				G: uint8(math.Round(float64(srgb.G) * 255)),
				B: uint8(math.Round(float64(srgb.B) * 255)),
				A: 255,
			}
			for _, name := range []string{"Sessions", "Scheduled tasks", "Settings"} {
				tab, ok := h.tt.AccessByRole(ui.RoleTab, name)
				if !ok {
					t.Fatalf("%s dark=%v: %s tab missing", look.name, dark, name)
				}
				cx := int(tab.Bounds.X + tab.Bounds.W/2)
				runs := 0
				inInk := false
				for y := int(tab.Bounds.Y); y < int(tab.Bounds.Y+tab.Bounds.H-18); y++ {
					ink := colorDistance(img.RGBAAt(cx, y), bgPix) > 60
					if ink && !inInk {
						runs++
					}
					inInk = ink
				}
				if runs == 0 {
					t.Errorf("%s dark=%v: tab %q icon band rendered no glyph", look.name, dark, name)
				}
				if name == "Settings" && runs < 3 {
					t.Errorf("%s dark=%v: Settings center column has %d ink runs, want the separated teeth and hollow hub of the Lucide gear",
						look.name, dark, runs)
				}
			}
			h.m.Close()
		}
	}
}

func colorDistance(a, b color.Color) float64 {
	ar, ag, ab, _ := a.RGBA()
	br, bg, bb, _ := b.RGBA()
	dr := float64(ar)/257 - float64(br)/257
	dg := float64(ag)/257 - float64(bg)/257
	db := float64(ab)/257 - float64(bb)/257
	return math.Sqrt(dr*dr + dg*dg + db*db)
}
