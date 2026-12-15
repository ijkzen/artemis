package clientui

import (
	"math"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clienttext"
)

// The context usage widget's measured metrics, from the reference's ring:
// a 24-viewBox circle of radius 10 stroked 4 wide shown 14 DIP tall, the
// track at a quarter of the color, the arc at seven tenths, starting at
// twelve o'clock, and the hover card's 320-wide panel with its 8-high bar.
const (
	contextRingViewBox float32 = 24
	contextRingRadius  float32 = 10
	contextRingStroke  float32 = 4
	contextRingSize    float32 = 14
	// ContextCardPanelWidth is the context card's popover width.
	ContextCardPanelWidth float32 = 320
	contextBarHeight      float32 = 8
	// contextCacheHitThreshold is the rate below which the cache-hit row
	// hides, as the reference's card hides it.
	contextCacheHitThreshold = 0.78
)

// UsageSnapshot is one turn's normalized token counts, the fields the
// context card breaks down.
type UsageSnapshot struct {
	Input, Output, Reasoning, CacheRead, CacheWrite int64
}

// ContextUsageInfo is one open session's context usage: the tokens the
// context carries now, the model's window, and the last turn's counts.
type ContextUsageInfo struct {
	// Used is the context's token count, as the last turn's input plus its
	// output left it. Zero means nothing measured.
	Used int64
	// Limit is the model's context window, 0 when the catalog lacks it.
	Limit int64
	// Last is the last turn's usage, nil when none reported.
	Last *UsageSnapshot
}

// Percent is the usage share of the window, 0 to 1, clamped.
func (info ContextUsageInfo) Percent() float64 {
	if info.Limit <= 0 {
		return 0
	}
	return math.Max(0, math.Min(float64(info.Used)/float64(info.Limit), 1))
}

// CacheHitRate is the last turn's cache reads over its input, 0 when the
// input carries none.
func (s UsageSnapshot) CacheHitRate() float64 {
	if s.Input <= 0 {
		return 0
	}
	return float64(s.CacheRead) / float64(s.Input)
}

// PaintContextRing draws the reference's context ring in the given glyph
// box: a track circle and the used share's arc, clockwise from twelve
// o'clock, both ends round-capped as the reference's round linecap does.
func PaintContextRing(p *ui.Painter, r ui.Rect, t *ui.Theme, percent float64) {
	scale := r.W / contextRingViewBox
	center := r.X + r.W/2
	middle := r.Y + r.H/2
	radius := contextRingRadius * scale
	stroke := contextRingStroke * scale
	track := contextRingCircle(center, middle, radius)
	p.StrokePolyline(track, stroke, t.Text.Alpha(0.25))
	if percent <= 0 {
		return
	}
	arc := contextRingArc(center, middle, radius, percent)
	p.StrokePolyline(arc, stroke, t.Text.Alpha(0.70))
	// The reference's round linecap: a dot at both ends of the arc — the
	// cap at twelve o'clock stays put while the arc's tail moves.
	first := arc[0]
	last := arc[len(arc)-1]
	for _, at := range [][2]float32{first, last} {
		p.Fill(ui.Rect{X: at[0] - stroke/2, Y: at[1] - stroke/2, W: stroke, H: stroke},
			t.Text.Alpha(0.70), stroke/2)
	}
}

// ContextRingGlyphRect insets a trigger's box to the centered glyph the
// reference draws its ring in: a 28-DIP ghost button carries a 14-DIP icon.
func ContextRingGlyphRect(r ui.Rect) ui.Rect {
	return ui.Rect{
		X: r.X + (r.W-contextRingSize)/2,
		Y: r.Y + (r.H-contextRingSize)/2,
		W: contextRingSize,
		H: contextRingSize,
	}
}

// contextRingCircle walks one full circle in half-degree steps.
func contextRingCircle(cx, cy, radius float32) [][2]float32 {
	return contextRingArc(cx, cy, radius, 1)
}

// contextRingArc walks the used share's arc, clockwise from twelve o'clock,
// in enough steps to read as a curve.
func contextRingArc(cx, cy, radius float32, percent float64) [][2]float32 {
	const steps = 48
	arc := make([][2]float32, 0, steps+1)
	sweep := 2 * math.Pi * math.Max(0, math.Min(percent, 1))
	for i := 0; i <= steps; i++ {
		angle := -math.Pi/2 + sweep*float64(i)/steps
		arc = append(arc, [2]float32{
			cx + radius*float32(math.Cos(angle)),
			cy + radius*float32(math.Sin(angle)),
		})
	}
	return arc
}

// FormatCompactTokens says a token count the compact way the reference's
// summary does: raw below a thousand, then one decimal of k or M.
func FormatCompactTokens(value int64) string {
	switch {
	case value < 1000:
		return itoa64(value)
	case value < 1_000_000:
		return fixedPoint(float64(value)/1000, 1) + "k"
	default:
		return fixedPoint(float64(value)/1_000_000, 1) + "M"
	}
}

// ContextSummaryLabel is the card header's right-aligned summary:
// `used / limit` in the compact form.
func ContextSummaryLabel(used, limit int64) string {
	if limit <= 0 {
		return FormatCompactTokens(used)
	}
	return FormatCompactTokens(used) + " / " + FormatCompactTokens(limit)
}

// ContextCacheHitRateLabel is the cache-hit row's rate, empty below the
// reference's display threshold.
func ContextCacheHitRateLabel(rate float64) string {
	if rate < contextCacheHitThreshold {
		return ""
	}
	return fixedPoint(rate*100, 1) + "%"
}

func fixedPoint(value float64, decimals int) string {
	whole := int64(value)
	frac := int64(math.Round((value - float64(whole)) * math.Pow(10, float64(decimals))))
	if frac >= int64(math.Pow(10, float64(decimals))) {
		whole++
		frac = 0
	}
	if decimals == 0 {
		return itoa64(whole)
	}
	return itoa64(whole) + "." + padLeft(itoa64(frac), decimals)
}

func padLeft(digits string, width int) string {
	for len(digits) < width {
		digits = "0" + digits
	}
	return digits
}

func itoa64(value int64) string {
	if value < 0 {
		return "-" + itoa64(-value)
	}
	if value < 10 {
		return string(rune('0' + value))
	}
	return itoa64(value/10) + string(rune('0'+value%10))
}

// ContextPercentLabel is the card's big percent, one decimal, as the
// reference formats it.
func ContextPercentLabel(percent float64) string {
	return fixedPoint(percent*100, 1) + "%"
}

// PaintContextBar draws the card's share bar: the used share of the window,
// split into the input's and the output's tones in the neutral palette the
// effort slider keeps.
func PaintContextBar(p *ui.Painter, r ui.Rect, t *ui.Theme, info ContextUsageInfo, input, output int64) {
	usedWidth := r.W * float32(info.Percent())
	if usedWidth <= 0 {
		return
	}
	p.Fill(ui.Rect{X: r.X, Y: r.Y, W: usedWidth, H: r.H}, t.Text.Alpha(0.55), r.H/2)
	total := input + output
	if total <= 0 {
		return
	}
	split := usedWidth * float32(input) / float32(total)
	if split > 0 && split < usedWidth {
		p.Fill(ui.Rect{X: r.X + split, Y: r.Y, W: usedWidth - split, H: r.H},
			t.Text.Alpha(0.30), r.H/2)
	}
}

// ModelContextUsageLabel is the context card's title, localized here so the
// widget carries its own words.
func ContextCardTitle(c *ui.Context) string {
	return clienttext.Msg(c, "composer.context.title", nil)
}
