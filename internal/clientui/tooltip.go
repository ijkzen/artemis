package clientui

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// ZCode's ControlHintTooltip look, for the single-line hint without a
// description (packages/ui/src/ControlHintTooltip.tsx:104-120,
// packages/ui/src/components/ui/tooltip.tsx:53-72): text-ui-sm at
// font-medium, px-2.5 py-1, rounded-lg, one border, no shadow, sideOffset
// 2, and a max width of min(28rem, 100vw - 1rem).
const (
	// TooltipMaxWidth is max-w-[min(28rem,calc(100vw-1rem))] at 16px rem.
	TooltipMaxWidth float32 = 448
	// TooltipViewportInset is the 1rem taken off the viewport cap.
	TooltipViewportInset float32 = 16
	// TooltipPaddingX and TooltipPaddingY are px-2.5 and py-1.
	TooltipPaddingX float32 = 10
	TooltipPaddingY float32 = 4
	// TooltipRadius is rounded-lg.
	TooltipRadius float32 = 8
	// TooltipOffset is ControlHintTooltip's sideOffset.
	TooltipOffset float32 = 2
	// TooltipFontSize is text-ui-sm: the 14px UI size less 2.
	TooltipFontSize float32 = 12
	// TooltipFontWeight is font-medium.
	TooltipFontWeight = 500
	// TooltipLineHeight is the line-height text-ui-sm inherits from the
	// page's 1.5.
	TooltipLineHeight float32 = 1.5
	// TooltipEnterDuration is tw-animate-css's default 150ms; the hint
	// enters 8 DIPs from the anchor (slide-in-from-*-2), at 95% (zoom-in-95)
	// and transparent (fade-in-0), and exits at 95% and transparent.
	TooltipEnterDuration         = 150 * time.Millisecond
	TooltipEnterOffset   float32 = 8
	TooltipEnterScale    float32 = 0.95
)

// tooltipEase is CSS's ease, which tw-animate-css's animate-in uses.
var tooltipEase = ui.CubicBezier(0.25, 0.1, 0.25, 1)

// TooltipSurface is ZCode's --color-tooltip fill: Zai Light's #f0f0f0 and
// Zai Dark's #2b2b2b (styles.css:768,934).
func TooltipSurface(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.Hex("#2b2b2b")
	}
	return ui.Hex("#f0f0f0")
}

// TooltipForeground is ZCode's --color-tooltip-foreground text color: Zai
// Light's #0d0d0d and Zai Dark's #f8f8f8 (styles.css:769,935).
func TooltipForeground(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.Hex("#f8f8f8")
	}
	return ui.Hex("#0d0d0d")
}

// Tooltip attaches ZCode's hover hint to anchor and returns anchor, so a
// builder chain can wrap itself: Tooltip(c, b, text). It keeps TooltipBase's
// timing, focus, disabled and dismissal behavior and describes anchor to
// assistive technology as Element.Tooltip does.
func Tooltip(c *ui.Context, anchor ui.Element, text string) ui.Element {
	if text == "" {
		return anchor
	}
	anchor.Description(text)
	ui.TooltipBase(c, anchor, func(tip ui.Element) {
		TooltipContent(c, tip, text)
	})
	return anchor
}

// TooltipContent styles tip as ZCode's hint and fills it with text, for a
// caller that builds its own TooltipBase tip (markdown link previews).
func TooltipContent(c *ui.Context, tip ui.Element, text string) {
	t := c.Theme()
	maxWidth := TooltipMaxWidth
	if width, _ := c.Size(); width-TooltipViewportInset < maxWidth {
		maxWidth = max(0, width-TooltipViewportInset)
	}
	tip.MaxWidth(maxWidth).
		Padding(TooltipPaddingY, TooltipPaddingX).
		Radius(TooltipRadius).
		BorderWidth(1).BorderColor(t.Border).
		Background(TooltipSurface(t)).TextColor(TooltipForeground(t)).
		FontSize(TooltipFontSize*textScale(c)).FontWeight(TooltipFontWeight).
		LineHeight(TooltipLineHeight).
		Margin(0, 0, TooltipOffset, 0)
	tip.AttachedOrigin()
	tip.Transition(ui.ElementTransition{
		Duration: TooltipEnterDuration,
		Ease:     tooltipEase,
		Enter:    &ui.Motion{Y: TooltipEnterOffset, Scale: TooltipEnterScale, Flip: true},
		Exit:     &ui.Motion{Scale: TooltipEnterScale},
	})
	tip.Children(func() { ui.Text(c, text) })
}
