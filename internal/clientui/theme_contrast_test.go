package clientui

import (
	"fmt"
	"math"
	"testing"

	"github.com/egoist/mygo/ui"
)

// The theme contrast table: every semantic foreground/background pair the
// design system composes must hold at least the floor the shipped palette
// measures, so a token regression fails here by arithmetic instead of
// passing a screenshot review by eye. WCAG 2.1 relative luminance over
// straight-alpha compositing; the floors are the shipped values rounded
// down to 0.1. Two shipped pairs sit under the AA targets on purpose —
// the dark palette's muted text on the input surface and the light
// warning state — and their comments say so; the floors lock them while
// the design decides whether to raise them.

// wcagLuminance is the relative luminance of a compositable color.
func wcagLuminance(c ui.Color) float64 {
	lin := func(v uint8) float64 {
		s := float64(v) / 255
		if s <= 0.04045 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

// wcagComposite composites fg over bg (straight alpha) into an opaque color.
func wcagComposite(fg, bg ui.Color) ui.Color {
	a := float64(fg.A) / 255
	mix := func(f, b uint8) uint8 {
		return uint8(math.Round(a*float64(f) + (1-a)*float64(b)))
	}
	return ui.Color{R: mix(fg.R, bg.R), G: mix(fg.G, bg.G), B: mix(fg.B, bg.B), A: 255}
}

// wcagRatio is the contrast ratio of one color over another, composited.
func wcagRatio(fg, bg ui.Color) float64 {
	over := fg
	if over.A != 255 {
		over = wcagComposite(over, bg)
	}
	hi, lo := wcagLuminance(over), wcagLuminance(bg)
	if hi < lo {
		hi, lo = lo, hi
	}
	return (hi + 0.05) / (lo + 0.05)
}

// contrastPair is one semantic color pair and the floor it must hold, per
// theme. The floors are the shipped palette's own measurements rounded
// down to 0.1, so the test is a regression lock on the shipped design.
type contrastPair struct {
	what string
	fg   func(t *ui.Theme) ui.Color
	bg   func(t *ui.Theme) ui.Color
	// minLight and minDark are the floors the pair holds in each theme.
	minLight, minDark float64
	// note explains a shipped pair that sits under an AA target.
	note string
}

func TestThemeContrastHoldsEverySemanticPair(t *testing.T) {
	pairs := []contrastPair{
		{what: "body text on the page",
			fg: func(t *ui.Theme) ui.Color { return t.Text }, bg: func(t *ui.Theme) ui.Color { return t.Background },
			minLight: 16.5, minDark: 16.5},
		{what: "body text on the input surface",
			fg: func(t *ui.Theme) ui.Color { return t.Text }, bg: func(t *ui.Theme) ui.Color { return InputSurface(t) },
			minLight: 17.5, minDark: 12.9},
		{what: "body text on the hovered input",
			fg: func(t *ui.Theme) ui.Color { return t.Text }, bg: func(t *ui.Theme) ui.Color { return InputSurfaceHover(t) },
			minLight: 15.0, minDark: 11.0},
		{what: "muted text on the page",
			fg: func(t *ui.Theme) ui.Color { return t.TextMuted }, bg: func(t *ui.Theme) ui.Color { return t.Background },
			minLight: 6.4, minDark: 5.0},
		{what: "muted text on the input surface",
			fg: func(t *ui.Theme) ui.Color { return t.TextMuted }, bg: func(t *ui.Theme) ui.Color { return InputSurface(t) },
			minLight: 6.6, minDark: 3.9,
			note: "the dark palette's own number is 3.99, under AA's 4.5 for body text; locked until the palette raises it"},
		{what: "muted text on the menu panel",
			fg: func(t *ui.Theme) ui.Color { return t.TextMuted }, bg: func(t *ui.Theme) ui.Color { return sidebarMenuColor(t.Dark) },
			minLight: 6.6, minDark: 3.9, note: "the same dark muted token over the menu surface"},
		{what: "body text on the hovered row",
			fg:       func(t *ui.Theme) ui.Color { return t.Text },
			bg:       func(t *ui.Theme) ui.Color { return wcagComposite(HoverFill(t), t.Background) },
			minLight: 15.0, minDark: 14.5},
		{what: "body text on the menu hover",
			fg: func(t *ui.Theme) ui.Color { return t.Text }, bg: func(t *ui.Theme) ui.Color { return MenuHoverFill(t) },
			minLight: 15.5, minDark: 11.0},
		{what: "tooltip text on the tooltip",
			fg: func(t *ui.Theme) ui.Color { return t.InverseText }, bg: func(t *ui.Theme) ui.Color { return t.Inverse },
			minLight: 16.8, minDark: 13.3},
		{what: "primary button label on its fill",
			fg: func(t *ui.Theme) ui.Color { return t.AccentText }, bg: func(t *ui.Theme) ui.Color { return t.Accent },
			minLight: 20.5, minDark: 20.5},
		{what: "primary button label on its hover",
			fg: func(t *ui.Theme) ui.Color { return t.AccentText }, bg: func(t *ui.Theme) ui.Color { return t.AccentHover },
			minLight: 15.0, minDark: 16.6},
		{what: "quietest metadata text on the page",
			fg: func(t *ui.Theme) ui.Color { return TextSubtle(t) }, bg: func(t *ui.Theme) ui.Color { return t.Background },
			minLight: 2.4, minDark: 2.4,
			note: "trailing metadata below AA by design; the floor keeps it from fading further"},
		{what: "the subtlest text step on the page",
			fg: func(t *ui.Theme) ui.Color { return TextSubtlest(t) }, bg: func(t *ui.Theme) ui.Color { return t.Background },
			minLight: 2.4, minDark: 2.1, note: "same class as TextSubtle"},
		{what: "danger text on the page",
			fg: func(t *ui.Theme) ui.Color { return t.Danger }, bg: func(t *ui.Theme) ui.Color { return t.Background },
			minLight: 4.2, minDark: 5.9},
		{what: "warning text on the page",
			fg: func(t *ui.Theme) ui.Color { return t.Warning }, bg: func(t *ui.Theme) ui.Color { return t.Background },
			minLight: 2.8, minDark: 7.6,
			note: "the light palette's own number is 2.82, under AA's 3.0 for large text; locked until the palette raises it"},
		{what: "success text on the page",
			fg: func(t *ui.Theme) ui.Color { return t.Success }, bg: func(t *ui.Theme) ui.Color { return t.Background },
			minLight: 4.1, minDark: 7.7},
		{what: "composer menu label on its highlighted fill",
			fg:       func(t *ui.Theme) ui.Color { return ComposerMenuTheme(t).AccentText },
			bg:       func(t *ui.Theme) ui.Color { return ComposerMenuTheme(t).Accent },
			minLight: 15.0, minDark: 11.0},
		{what: "sidebar label on the sidebar",
			fg:       func(t *ui.Theme) ui.Color { return SidebarTheme(t).Text },
			bg:       func(t *ui.Theme) ui.Color { return SidebarTheme(t).Background },
			minLight: 15.5, minDark: 16.5},
	}
	for _, theme := range []struct {
		name  string
		theme *ui.Theme
	}{
		{name: "light", theme: LightTheme()},
		{name: "dark", theme: DarkTheme()},
	} {
		t.Run(theme.name, func(t *testing.T) {
			t.Parallel()
			for _, pair := range pairs {
				pair := pair
				t.Run(pair.what, func(t *testing.T) {
					t.Parallel()
					got := wcagRatio(pair.fg(theme.theme), pair.bg(theme.theme))
					want := pair.minLight
					if theme.name == "dark" {
						want = pair.minDark
					}
					if got < want {
						t.Errorf("%s: %.2f < %.2f%s", pair.what, got, want, noteSuffix(pair.note))
					}
				})
			}
		})
	}
}

func noteSuffix(note string) string {
	if note == "" {
		return ""
	}
	return fmt.Sprintf(" (%s)", note)
}
