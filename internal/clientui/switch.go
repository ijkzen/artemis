package clientui

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// Switch is Artemis's shared toggle switch: MyGo's SwitchBase wearing the
// reference ZCode switch palette (components/ui/switch.tsx).
//
// MyGo's stock ui.Switch fills an on track with t.Accent and paints its knob
// in hardcoded white, while ZCode pairs a bg-primary track with a
// bg-primary-foreground thumb (black on dark, white on light) and paints the
// unchecked track in primary/30. Keeping both colors on theme tokens keeps
// the thumb visible over the track in both appearances.
func Switch(c *ui.Context, on *bool) ui.Element {
	t := c.Theme()
	rtl := c.Direction() == ui.RightToLeft
	// Build the base first so a preceding c.Key binds to the switch itself.
	sw := ui.SwitchBase(c, on).Size(t.Space(9), t.Space(5)).Radius(t.Space(2.5))
	target := float32(0)
	if *on {
		target = 1
	}
	pos := sw.Animate("knob", target, 140*time.Millisecond)
	offTrack := t.Accent.Alpha(0.30)
	sw.Background(offTrack.Mix(t.Accent, pos))
	sw.Draw(func(p *ui.Painter, r ui.Rect) {
		in := t.Space(0.5)
		d := r.H - 2*in
		// On at the end: the left right to left, as UISwitch mirrors.
		at := pos
		if rtl {
			at = 1 - pos
		}
		knob := ui.Rect{X: r.X + in + at*(r.W-r.H), Y: r.Y + in, W: d, H: d}
		p.Fill(knob, t.AccentText, d/2)
	})
	return sw
}
