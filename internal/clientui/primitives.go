package clientui

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clienttext"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// Density selects the control metrics for a form factor.
type Density uint8

const (
	// DensityCompact is the desktop's keyboard-and-pointer density.
	DensityCompact Density = iota
	// DensityComfortable provides touch-sized controls and readable mobile text.
	DensityComfortable
)

// quietActionMetrics is one icon action's metrics by density: the compact
// 28 the pointer shell uses and the comfortable 44 the touch shell
// requires (DESIGN.md §3.1), with the icon size and radius that fit each.
// Hand-drawn icon actions must take these instead of the desktop's
// IconControlSize, or the touch shell ships 28-DIP targets.
func quietActionMetrics(d Density) (size, iconSize, radius float32) {
	if d == DensityComfortable {
		return 44, 20, 8
	}
	return IconControlSize, 14, 6
}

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
		row.Padding(8, 12).MinHeight(44).FontSize(16 * textScale(c))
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
	size, iconSize, radius := quietActionMetrics(density)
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

// TouchButtonOptions describes a touch action button in semantic terms. Primary
// marks the screen's main action (DESIGN.md P2); Destructive colors only the
// label in the danger token on a neutral fill (COL-09, PERM-02); Tooltip carries
// the reason when a control is disabled (STA-05).
type TouchButtonOptions struct {
	Key         string
	Label       string
	Tooltip     string
	Icon        *ui.SVG
	Primary     bool
	Destructive bool
	Disabled    bool
	// AutoFocus gives this button the focus once when it mounts (PERM-02's
	// safe default option).
	AutoFocus bool
}

// TouchButton renders a text action with touch metrics: at least 44×44 DIP
// target, 16-DIP body text that follows TextScale, 6-DIP button radius, and no
// border or shadow at rest (DESIGN.md §3.1, §4.3, SPC-03, A11Y-03, SHP-01).
func TouchButton(c *ui.Context, o TouchButtonOptions) ui.Element {
	t := c.Theme()
	button := ui.ButtonBase(c.Key(o.Key)).Justify(ui.Center).AlignItems(ui.Center).
		Gap(Space8).MinHeight(44).Padding(Space8, Space16).Radius(6).
		Disabled(o.Disabled).Label(o.Label)
	foreground := t.Text
	if o.Primary {
		foreground = t.AccentText
		switch {
		case !o.Disabled && button.Pressed():
			button.Background(t.AccentPressed)
		case !o.Disabled && button.Hovered():
			button.Background(t.AccentHover)
		default:
			button.Background(t.Accent)
		}
	} else {
		switch {
		case !o.Disabled && button.Pressed():
			button.Background(t.SurfacePressed)
		case !o.Disabled && button.Hovered():
			button.Background(t.SurfaceHover)
		default:
			button.Background(t.Surface)
		}
		if o.Destructive {
			foreground = t.Danger
		}
	}
	if o.Disabled {
		button.Opacity(0.4)
	}
	if o.Tooltip != "" {
		Tooltip(c, button, o.Tooltip)
	}
	if o.AutoFocus {
		button.AutoFocus()
	}
	button.Children(func() {
		if o.Icon != nil {
			ui.Icon(c, o.Icon).FontSize(16).TextColor(foreground).Shrink(0)
		}
		ui.Text(c, o.Label).FontSize(16 * textScale(c)).TextColor(foreground).SingleLine().MinWidth(0)
	})
	return button
}

// touchSearchField is SearchField's touch density: one quiet Surface box 44 DIP
// high with a Lucide magnifier, 16-DIP input text (which also keeps iOS from
// zooming on focus), Escape clearing a non-empty query, and a 44×44 clear
// button with its own localized label and tooltip. The box's height never
// changes when the clear button appears.
func touchSearchField(c *ui.Context, o SearchFieldOptions) ui.Element {
	t := c.Theme()
	scale := textScale(c)
	rightPad := Space12
	if *o.Query != "" {
		rightPad = Space4
	}
	box := ui.Row(c.Key(o.Key+"-box")).FillWidth().Height(44).AlignItems(ui.Center).
		Padding(0, rightPad, 0, Space12).Gap(Space8).
		Background(t.Surface).Radius(6).BorderWidth(Hairline).BorderColor(t.Border).
		Role(ui.RoleSearch).Label(o.Label).Cursor(ui.CursorText)
	var in ui.Element
	box.Children(func() {
		ui.Icon(c, icons.Search).FontSize(20).TextColor(t.TextMuted).Shrink(0)
		in = ui.TextInput(c.Key(o.Key), o.Query).
			Grow(1).Basis(0).MinWidth(0).Padding(0).Radius(0).
			Background(ui.Transparent).BorderWidth(0).FontSize(16 * scale).
			Placeholder(o.Placeholder).Label(o.Label).
			OnTextKey(func(k ui.TextKey) bool {
				if k.Key == ui.KeyEscape && *o.Query != "" {
					*o.Query = ""
					return true
				}
				return false
			})
		if *o.Query != "" {
			clearLabel := o.ClearLabel
			if clearLabel == "" {
				clearLabel = clienttext.Msg(c, "mobile.sessions.clearFilter", nil)
			}
			if QuietIcon(c, o.Key+"-clear", clearLabel, clearLabel, icons.Close,
				QuietIconOptions{Density: DensityComfortable}).Clicked() {
				*o.Query = ""
				in.Focus()
			}
		}
	})
	if box.Clicked() {
		in.Focus()
	}
	if in.Focused() {
		box.BorderColor(InputBorderFocused(t))
	}
	return box
}
