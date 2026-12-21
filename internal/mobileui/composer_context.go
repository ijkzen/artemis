package mobileui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The mobile composer's context usage meter: the desktop toolbar ring's
// touch twin. The chip names the used share and opens a sheet with the
// card the desktop's popover carries — the used share's bar, the last
// turn's input/output/reasoning breakdown, and the cache hit rate.

// contextRingButton is the action row's meter: the ring alone, the
// desktop toolbar ring's touch twin — no label beside it, and no chevron:
// it is a meter, not a picker. The accessible name keeps the percent.
// Nothing shows while no usage is measured, as the desktop's renderable
// rule keeps the ring off until real usage.
func (co *mobileComposer) contextRingButton(c *ui.Context) {
	if co.actions.ContextUsage == nil {
		return
	}
	usage := co.actions.ContextUsage()
	if usage.Used <= 0 {
		return
	}
	t := c.Theme()
	chip := ui.ButtonBase(c.Key("context-ring")).Padding(4, 8).Radius(6).
		AlignItems(ui.Center).Justify(ui.Center).MinWidth(44).MinHeight(44).Shrink(0)
	percent := clientui.ContextPercentLabel(usage.Percent())
	chip.Label(msg(c, "composer.context.button", map[string]any{"percent": percent}))
	switch {
	case chip.Pressed():
		chip.Background(t.SurfacePressed)
	case chip.Hovered():
		chip.Background(t.SurfaceHover)
	}
	chip.Children(func() {
		glyph := ui.Box(c.Key("context-ring-glyph")).Size(16, 16)
		glyph.Draw(func(p *ui.Painter, r ui.Rect) {
			clientui.PaintContextRing(p, clientui.ContextRingGlyphRect(r), t, usage.Percent())
		})
	})
	if chip.Clicked() {
		co.contextOpen = true
	}
}

// contextSheet is the meter's card on touch: the same content the
// desktop's popover carries, in the shared bottom sheet — it sizes to its
// content, caps its width on wide screens, and closes by drag, a tap
// outside, or back, the platform sheet's own ways.
func (co *mobileComposer) contextSheet(c *ui.Context) {
	if !co.contextOpen {
		return
	}
	if co.actions.ContextUsage == nil {
		co.contextOpen = false
		return
	}
	usage := co.actions.ContextUsage()
	clientui.MobileSheet(c, &co.contextOpen, clientui.MobileSheetOptions{
		FitContent: true,
		MaxWidth:   480,
		Label:      msg(c, "composer.context.title", nil),
	}, func() {
		ui.Column(c).Padding(4, 16, 24, 16).Gap(8).FillWidth().Children(func() {
			ui.Text(c, msg(c, "composer.context.title", nil)).FontSize(20).FontWeight(600)
			co.contextCard(c, usage)
		})
	})
}

// contextCard is the sheet's body: the title and compact summary, the used
// share's bar, and the last turn's breakdown with the cache hit rate, as
// the desktop's card reads.
func (co *mobileComposer) contextCard(c *ui.Context, usage clientui.ContextUsageInfo) {
	t := c.Theme()
	used := usage.Last
	input, output, reasoning := int64(0), int64(0), int64(0)
	cacheRate := 0.0
	if used != nil {
		input, output, reasoning = used.Input, used.Output, used.Reasoning
		cacheRate = used.CacheHitRate()
	}
	ui.Column(c).Padding(12).Gap(8).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "composer.context.title", nil)).FontSize(12).
				FontWeight(500).TextColor(t.TextMuted).Grow(1)
			ui.Text(c, clientui.ContextSummaryLabel(usage.Used, usage.Limit)).
				FontSize(12).FontWeight(500).TextColor(t.TextMuted)
		})
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, clientui.ContextPercentLabel(usage.Percent())).
				FontSize(15).FontWeight(500).Grow(1)
			if used != nil {
				ui.Text(c, msg(c, "composer.context.lastTurn", nil)).FontSize(11).
					TextColor(t.TextMuted)
			}
		})
		bar := ui.Box(c.Key("context-bar")).Height(8).Radius(4).Grow(1).
			Background(t.Text.Alpha(0.08))
		bar.Draw(func(p *ui.Painter, r ui.Rect) {
			clientui.PaintContextBar(p, r, t, usage, input, output)
		})
	})
	if used == nil {
		return
	}
	ui.Box(c).Height(1).FillWidth().Background(t.Border)
	ui.Column(c).Padding(12).Gap(4).Children(func() {
		co.contextRow(c, msg(c, "composer.context.input", nil), input, usage.Used)
		co.contextRow(c, msg(c, "composer.context.output", nil), output, usage.Used)
		if reasoning > 0 {
			co.contextRow(c, msg(c, "composer.context.reasoning", nil), reasoning, usage.Used)
		}
		if rate := clientui.ContextCacheHitRateLabel(cacheRate); rate != "" {
			ui.Row(c.Key("context-cache")).Gap(8).AlignItems(ui.Center).Padding(4, 0).Children(func() {
				ui.Text(c, msg(c, "composer.context.cacheHitRate", nil)).FontSize(12).
					TextColor(t.TextMuted).Grow(1)
				ui.Text(c, rate).FontSize(12).FontWeight(500)
			})
		}
	})
}

// contextRow is one breakdown line: the label, and the token count with
// its share of the context, the reference's read.
func (co *mobileComposer) contextRow(c *ui.Context, label string, tokens, used int64) {
	t := c.Theme()
	ui.Row(c.Key("context-row-" + label)).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Box(c).Size(8, 8).Radius(2).Border(1, t.Border).Background(t.Text.Alpha(0.30))
		ui.Text(c, label).FontSize(12).TextColor(t.TextMuted).Grow(1)
		share := ""
		if used > 0 {
			share = clientui.ContextPercentLabel(float64(tokens) / float64(used))
		}
		ui.Text(c, share).FontSize(12).SingleLine().MinWidth(48).TextAlign(ui.End)
		ui.Text(c, clientui.FormatCompactTokens(tokens)).FontSize(12).SingleLine().
			MinWidth(56).TextAlign(ui.End)
	})
}
