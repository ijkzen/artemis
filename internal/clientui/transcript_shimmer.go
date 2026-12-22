package clientui

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// The reference's running state is a moving band, not a spinning icon: its
// "Working" label and a running tool's verb paint a 4 s gradient across the
// glyphs (ZCode's animated-gradient-text). MyGo cannot clip a background to
// text, so the same look is composited: a soft copy under the strong copy,
// whose mask opens a band that sweeps across them.
const (
	// shimmerPeriod is the reference's 4 s gradient cycle.
	shimmerPeriod = 4 * time.Second
	// shimmerBand is the half width of the moving band as a share of the
	// text's width. The reference ramps over 16% of a 300%-wide image,
	// which is 48% of the visible box.
	shimmerBand = 0.48
	// shimmerSoft is the band's fill: the text color at the reference's
	// 22% soft stop.
	shimmerSoft = 0.22
)

// transcriptShimmerText draws text with the reference's scanning shimmer:
// the glyphs are the strong color except through a soft band that runs
// left to right over the first half of the cycle and rests over the second,
// as the reference's background-position does. The stack is clipped to its
// own box, so a shrunk single line keeps the base copy's measurement.
func transcriptShimmerText(c *ui.Context, key, text string, size float32, strong ui.Color, shrink float32) {
	transcriptShimmerTextWeighted(c, key, text, size, strong, 0, shrink)
}

// transcriptShimmerTextWeighted is transcriptShimmerText with an explicit
// font weight, for the reference's medium-weight compacting marker.
func transcriptShimmerTextWeighted(c *ui.Context, key, text string, size float32, strong ui.Color, weight int, shrink float32) {
	if text == "" {
		return
	}
	style := func(el ui.Element) ui.Element {
		if weight > 0 {
			return el.FontWeight(weight)
		}
		return el
	}
	if c.Preferences().ReduceMotion {
		style(ui.Text(c, text).FontSize(size).TextColor(strong).SingleLine()).Shrink(shrink)
		return
	}
	stack := ui.Row(c.Key("shimmer-"+key)).Shrink(shrink).ClipInset(0, 0, 0, 0, 0)
	phase := stack.Loop("shimmer-"+key, shimmerPeriod, ui.Linear)
	soft := strong.Alpha(shimmerSoft)
	stack.Children(func() {
		style(ui.Text(c, text).FontSize(size).TextColor(soft).SingleLine().AccessHidden(true))
		overlay := style(ui.Text(c, text).FontSize(size).TextColor(strong).SingleLine().
			Absolute().Left(0).Top(0))
		if stops := shimmerStops(phase); len(stops) > 0 {
			overlay.MaskLinearGradient(ui.LinearGradient{Angle: 90, Stops: stops})
		}
	})
}

// shimmerStops is the strong copy's mask for one phase: opaque away from
// the band and transparent through its middle, so the soft copy shows
// there. The band's center runs from just off the left edge to just off the
// right over the first half of the cycle; over the second half it is out of
// the box and the mask is nil, which the caller reads as fully strong.
// designlint:allow raw-color: 蒙版渐变的黑 α stop，非调色板 token；2026-12-23 确认
func shimmerStops(phase float32) []ui.GradientStop {
	if phase < 0 || phase >= 0.5 {
		return nil
	}
	center := 4*phase - 0.5
	half := float32(shimmerBand)
	if center <= -half || center >= 1+half {
		return nil
	}
	alphaAt := func(at float32) float32 {
		d := at - center
		if d < 0 {
			d = -d
		}
		return min(1, d/half)
	}
	points := [5]float32{0, center - half, center, center + half, 1}
	stops := make([]ui.GradientStop, 0, len(points))
	for _, at := range points {
		at = min(max(at, 0), 1)
		if n := len(stops); n > 0 && stops[n-1].At == at {
			// A clamped pair collapses to one stop.
			continue
		}
		stops = append(stops, ui.GradientStop{
			Color: ui.RGBA(0, 0, 0, alphaAt(at)),
			At:    at,
		})
	}
	if len(stops) < 2 {
		return nil
	}
	return stops
}
