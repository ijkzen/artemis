package mobileui

import (
	"image/color"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The session header carries the title, back and panel actions without
// duplicating the transcript's Working status or the model chip, and the
// router reaches the session list and draft pages from it. Header band
// geometry rides the session audit fixture.
func TestMobileSessionHeaderContentAndDraftNavigation(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.Frame()

	_, ok := h.tt.AccessByRole(ui.RoleText, "Wire test")
	if !ok {
		t.Fatalf("session title missing: %q", h.tt.Texts())
	}
	if h.tt.HasText("Running") {
		t.Errorf("the header carries the session status the transcript's Working row owns: %q", h.tt.Texts())
	}
	if h.tt.HasText("openai/gpt-test") {
		t.Errorf("the header carries the model the composer's chip owns: %q", h.tt.Texts())
	}
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "Back"); !ok {
		t.Fatalf("back action missing: %q", h.tt.Texts())
	}
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "Toggle side pane"); !ok {
		t.Fatalf("panel toggle action missing: %q", h.tt.Texts())
	}
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "Review changes"); ok {
		t.Fatalf("header still carries the old review action: %q", h.tt.Texts())
	}

	h.m.popToWorkspaces()
	h.tt.Frame()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open the session list: %v", err)
	}
	h.tt.Advance(300 * time.Millisecond)
	h.tt.Frame()
	if _, ok := h.tt.AccessByRole(ui.RoleHeading, "repo"); !ok {
		t.Fatalf("session list heading missing: %q", h.tt.Texts())
	}
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("open the draft page: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleHeading, "New session")
		return ok
	}, "the prepared draft page heading")
	settleMobileRoute(h.tt)
	if _, ok := h.tt.AccessByRole(ui.RoleHeading, "New session"); !ok {
		t.Fatalf("draft heading missing: %q", h.tt.Texts())
	}
}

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
