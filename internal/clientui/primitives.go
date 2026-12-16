package clientui

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
)

// Density selects the control metrics for a form factor.
type Density uint8

const (
	// DensityCompact is the desktop's keyboard-and-pointer density.
	DensityCompact Density = iota
	// DensityComfortable provides touch-sized controls and readable mobile text.
	DensityComfortable
)

func textScale(c *ui.Context) float32 {
	scale := c.Preferences().TextScale
	if scale <= 0 {
		return 1
	}
	return scale
}

// TextScale is the user's text scale, the multiplier a fixed-size surface
// composes its fonts and scroll caps with (A11Y-06); icons and paddings
// stay put, as the approval card's rows do.
func TextScale(c *ui.Context) float32 { return textScale(c) }

// runningRing draws the running state as a short arc turning on a quiet
// track, the desktop session row's indicator. It shows the arc at rest
// instead of turning it while the desktop asks for less motion, and it
// names itself for assistive technology.
func runningRing(c *ui.Context, size float32, label string) ui.Element {
	t := c.Theme()
	stroke := max(1.5, size/10)
	reduced := c.Preferences().ReduceMotion
	ring := ui.Box(c).Size(size, size).Shrink(0).Role(ui.RoleProgress).
		Range(0, 1, -1).Label(label)
	ring.Draw(func(p *ui.Painter, r ui.Rect) {
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		radius := (min(r.W, r.H) - stroke) / 2
		var track ui.Path
		track.Circle(cx, cy, radius)
		p.StrokePath(&track, stroke, t.TextMuted.Alpha(0.22))
		// A turn every 1.2 s, clockwise: the arc reads as activity, not as
		// a value the session has none of.
		const turn = 1200 * time.Millisecond
		phase := float32(0)
		if !reduced {
			phase = float32(p.Now().UnixMilli()%turn.Milliseconds()) / float32(turn.Milliseconds())
			p.AnimationFrameRate(30)
		}
		circumference := 2 * math.Pi * radius
		sweep := circumference / 4
		var arc ui.Path
		arc.Circle(cx, cy, radius).Dash(-phase*circumference, sweep, circumference-sweep)
		p.StrokePath(&arc, stroke, t.TextMuted)
	})
	return ring
}

// QuietRowOptions adjusts a quiet row for its form factor.
type QuietRowOptions struct {
	Density Density
}

// QuietRow is a row without a resting face, with shared selection and input
// states and ButtonBase's keyboard and accessibility behavior.
func QuietRow(c *ui.Context, key string, selected bool, build func(), options ...QuietRowOptions) ui.Element {
	t := c.Theme()
	density := DensityCompact
	if len(options) > 0 {
		density = options[0].Density
	}
	row := ui.ButtonBase(c.Key(key)).Justify(ui.Start).AlignItems(ui.Center).Gap(8).
		Radius(8).FillWidth()
	if density == DensityComfortable {
		row.Padding(8, 12).Height(44).FontSize(16 * textScale(c))
	} else {
		row.Padding(4, 8)
	}
	switch {
	case selected:
		row.Background(t.SurfacePressed)
	case row.Pressed():
		row.Background(t.SurfacePressed)
	case row.Hovered():
		row.Background(t.SurfaceHover)
	}
	row.Children(build)
	return row
}

// QuietIconOptions adjusts an icon action for its form factor.
type QuietIconOptions struct {
	Density Density
}

// QuietIcon is an icon-only action with shared input states and an accessible
// label. Comfortable density provides a 44x44 touch target.
func QuietIcon(c *ui.Context, key, label, tooltip string, icon *ui.SVG, options ...QuietIconOptions) ui.Element {
	t := c.Theme()
	density := DensityCompact
	if len(options) > 0 {
		density = options[0].Density
	}
	size, iconSize, radius := float32(28), float32(14), float32(6)
	if density == DensityComfortable {
		size, iconSize, radius = 44, 20, 8
	}
	button := ui.ButtonBase(c.Key(key)).Width(size).Height(size).Radius(radius).Center().
		Label(label)
	Tooltip(c, button, tooltip)
	switch {
	case button.Pressed():
		button.Background(t.SurfacePressed)
	case button.Hovered():
		button.Background(t.SurfaceHover)
	}
	button.Children(func() { ui.Icon(c, icon).FontSize(iconSize).TextColor(t.TextMuted) })
	return button
}
