package clientui_test

import (
	"image"
	"strconv"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The switch's thumb and track must never share a color: dark ON is a white
// track with a black thumb, light ON is a black track with a white thumb
// (ZCode switch.tsx's bg-primary + bg-primary-foreground), and OFF pairs a
// 30% accent track with the same thumb color.
func TestSwitchTrackAndThumbContrastInLightAndDark(t *testing.T) {
	t.Parallel()

	for _, dark := range []bool{true, false} {
		theme := clientui.ThemeFor(dark)
		on, off := true, false
		tt := ui.NewTesterWith(func(c *ui.Context) {
			c.SetTheme(clientui.ThemeFor(dark))
			ui.Column(c).Fill().Background(theme.Background).Padding(16).Gap(16).Children(func() {
				ui.Row(c).Gap(16).Children(func() {
					clientui.Switch(c, &on).Label("On switch")
					clientui.Switch(c, &off).Label("Off switch")
				})
			})
		}, 240, 120, ui.TesterOptions{
			Dark:        dark,
			Now:         time.Unix(1_700_000_000, 0),
			Preferences: ui.Preferences{ReduceMotion: true},
		})

		onInfo, ok := tt.AccessByRole(ui.RoleSwitch, "On switch")
		if !ok || !onInfo.Checked || onInfo.Bounds.W != 36 || onInfo.Bounds.H != 20 {
			t.Fatalf("dark=%v on switch a11y = %+v (found %v), want checked 36x20 switch", dark, onInfo, ok)
		}
		offInfo, ok := tt.AccessByRole(ui.RoleSwitch, "Off switch")
		if !ok || offInfo.Checked {
			t.Fatalf("dark=%v off switch a11y = %+v (found %v), want unchecked switch", dark, offInfo, ok)
		}

		// The unchecked track is 30% of Accent composited over Background.
		offTrack := theme.Accent.Alpha(0.30)
		a := float32(offTrack.A) / 255
		mixCh := func(fg, bg uint8) uint8 {
			return uint8(float32(fg)*a + float32(bg)*(1-a) + 0.5)
		}
		wantOffTrack := ui.Color{
			R: mixCh(offTrack.R, theme.Background.R),
			G: mixCh(offTrack.G, theme.Background.G),
			B: mixCh(offTrack.B, theme.Background.B),
		}

		img := tt.Image()
		assertPixelNear(t, img, onInfo.Bounds.X+onInfo.Bounds.W-onInfo.Bounds.H/2, onInfo.Bounds.Y+onInfo.Bounds.H/2, theme.AccentText, 3, "dark="+strconv.FormatBool(dark)+" ON knob")
		assertPixelNear(t, img, onInfo.Bounds.X+onInfo.Bounds.W/4, onInfo.Bounds.Y+onInfo.Bounds.H/2, theme.Accent, 3, "dark="+strconv.FormatBool(dark)+" ON track")
		assertPixelNear(t, img, offInfo.Bounds.X+offInfo.Bounds.H/2, offInfo.Bounds.Y+offInfo.Bounds.H/2, theme.AccentText, 3, "dark="+strconv.FormatBool(dark)+" OFF knob")
		assertPixelNear(t, img, offInfo.Bounds.X+3*offInfo.Bounds.W/4, offInfo.Bounds.Y+offInfo.Bounds.H/2, wantOffTrack, 4, "dark="+strconv.FormatBool(dark)+" OFF track")
	}
}

// Switch keeps SwitchBase's behavior contract: clicking or pressing Space
// flips *on once, slides the knob to the matching end, mirrors Checked into
// the accessibility tree, honors a pending c.Key, and ignores input while
// disabled.
func TestSwitchTogglesKnobAndRespectsDisabled(t *testing.T) {
	t.Parallel()

	value := false
	disabled := false
	changed := 0
	tt := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(true))
		ui.Column(c).Padding(16).Children(func() {
			c.Key("notif-switch")
			sw := clientui.Switch(c, &value).Label("Notifications").Disabled(disabled)
			if sw.Changed() {
				changed++
			}
		})
	}, 240, 120, ui.TesterOptions{Dark: true, Now: time.Unix(1_700_000_000, 0)})

	theme := clientui.ThemeFor(true)
	info, ok := tt.AccessByRole(ui.RoleSwitch, "Notifications")
	if !ok || info.Checked {
		t.Fatalf("initial switch a11y = %+v (found %v), want unchecked", info, ok)
	}
	cx, cy := info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2

	tt.ClickAt(cx, cy)
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if !value || changed != 1 {
		t.Fatalf("after click: value=%v changed=%d, want true and 1", value, changed)
	}
	info, _ = tt.AccessByRole(ui.RoleSwitch, "Notifications")
	if !info.Checked {
		t.Fatalf("after click a11y Checked = false, want true")
	}
	assertPixelNear(t, tt.Image(), info.Bounds.X+info.Bounds.W-info.Bounds.H/2, info.Bounds.Y+info.Bounds.H/2, theme.AccentText, 3, "knob after turning on")

	// The switch holds focus from the click, so Space turns it back off.
	tt.Key(0, ui.KeySpace)
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if value || changed != 2 {
		t.Fatalf("after Space: value=%v changed=%d, want false and 2", value, changed)
	}
	info, _ = tt.AccessByRole(ui.RoleSwitch, "Notifications")
	assertPixelNear(t, tt.Image(), info.Bounds.X+info.Bounds.H/2, info.Bounds.Y+info.Bounds.H/2, theme.AccentText, 3, "knob after Space off")

	disabled = true
	tt.Frame()
	tt.ClickAt(cx, cy)
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	info, _ = tt.AccessByRole(ui.RoleSwitch, "Notifications")
	if !info.Disabled || value || changed != 2 {
		t.Fatalf("disabled switch toggled: disabled=%v value=%v changed=%d", info.Disabled, value, changed)
	}
}

func assertPixelNear(t *testing.T, img *image.RGBA, x, y float32, want ui.Color, tol uint8, label string) {
	t.Helper()
	got := img.RGBAAt(int(x), int(y))
	near := func(a, b uint8) bool {
		d := int(a) - int(b)
		if d < 0 {
			d = -d
		}
		return d <= int(tol)
	}
	if !near(got.R, want.R) || !near(got.G, want.G) || !near(got.B, want.B) {
		t.Errorf("%s at (%d,%d) = #%02x%02x%02x, want ~#%02x%02x%02x", label, int(x), int(y), got.R, got.G, got.B, want.R, want.G, want.B)
	}
}
