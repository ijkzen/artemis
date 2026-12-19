package clientui_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"github.com/ijkzen/artemis/internal/clientui"
)

const tooltipTestDelay = 120 * time.Millisecond

func newTooltipTester(t *testing.T, text string, dark bool, width, height int, prefs ui.Preferences) *ui.Tester {
	t.Helper()
	tt := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(dark))
		ui.Column(c).Padding(80, 40).Children(func() {
			b := ui.ButtonBase(c.Key("tip-anchor")).Width(80).Height(28).Label("Anchor")
			clientui.Tooltip(c, b, text)
		})
	}, width, height, ui.TesterOptions{Preferences: prefs})
	tt.Frame()
	return tt
}

func hoverAnchor(t *testing.T, tt *ui.Tester) ui.Rect {
	t.Helper()
	anchor, ok := tt.Access("Anchor")
	if !ok {
		t.Fatal("the anchor is not in the accessible tree")
	}
	tt.Move(anchor.Bounds.X+anchor.Bounds.W/2, anchor.Bounds.Y+anchor.Bounds.H/2)
	return anchor.Bounds
}

func settleTooltip(t *testing.T, tt *ui.Tester) ui.Rect {
	t.Helper()
	tt.Advance(tooltipTestDelay)
	tt.Advance(clientui.TooltipEnterDuration) // MyGo runs 150ms at ~16ms frames
	tt.Advance(50 * time.Millisecond)
	tt.Frame()
	tip, ok := tt.AccessByRole(ui.RoleTooltip, "")
	if !ok {
		t.Fatalf("no tooltip shown; texts=%q", tt.Texts())
	}
	return tip.Bounds
}

func tooltipNear(a, b float32) bool { return math.Abs(float64(a-b)) <= 0.05 }

func tooltipPixel(t *testing.T, tt *ui.Tester, x, y float32) (r, g, b uint8) {
	t.Helper()
	img := tt.Image()
	if img == nil {
		t.Fatal("no rendered frame")
	}
	cr, cg, cb, _ := img.At(int(math.Round(float64(x))), int(math.Round(float64(y)))).RGBA()
	return uint8(cr >> 8), uint8(cg >> 8), uint8(cb >> 8)
}

// TestTooltipMatchesZCodeControlHint pins the rendered hint to ZCode's
// ControlHintTooltip without a description: Zai's tooltip fill and text,
// the 1px 10% border, 8px radius, 10/4 padding, 12px/500 text at 1.5 line
// height, 2px offset above the centered trigger, and no shadow.
func TestTooltipMatchesZCodeControlHint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		dark   bool
		bg     uint8
		border uint8
		page   uint8
	}{
		{"light", false, 0xf0, 217, 0xf8},
		{"dark", true, 0x2b, 64, 0x16},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tt := newTooltipTester(t, "Open settings", tc.dark, 400, 240, ui.Preferences{})
			anchor := hoverAnchor(t, tt)
			tip := settleTooltip(t, tt)
			text, ok := tt.Find("Open settings")
			if !ok {
				t.Fatalf("no tooltip text; texts=%q", tt.Texts())
			}
			// 12px * 1.5 line height = 18, plus 4 DIP padding top and
			// bottom and a 1 DIP border: 28 high.
			if !tooltipNear(tip.H, 28) {
				t.Errorf("tooltip height = %v, want 28", tip.H)
			}
			if !tooltipNear(anchor.Y-(tip.Y+tip.H), clientui.TooltipOffset) {
				t.Errorf("tooltip bottom %v is %v above anchor top %v, want %v", tip.Y+tip.H, anchor.Y-(tip.Y+tip.H), anchor.Y, clientui.TooltipOffset)
			}
			if !tooltipNear(tip.X+tip.W/2, anchor.X+anchor.W/2) {
				t.Errorf("tooltip center x = %v, want anchor center %v", tip.X+tip.W/2, anchor.X+anchor.W/2)
			}
			// The text sits inside the border and the 10/4 padding.
			if !tooltipNear(text.H, 18) || !tooltipNear(text.X-tip.X, 11) || !tooltipNear(text.Y-tip.Y, 5) {
				t.Errorf("text = %+v inside tooltip %+v, want height 18 at (11, 5)", text, tip)
			}
			if !tooltipNear(tip.W-text.W, 22) {
				t.Errorf("tooltip width %v - text width %v = %v, want 22 (10+10 padding and 1+1 border)", tip.W, text.W, tip.W-text.W)
			}
			midY := tip.Y + tip.H/2
			// Inside fill: #f0f0f0 light, #2b2b2b dark.
			if r, g, b := tooltipPixel(t, tt, tip.X+4, midY); r != tc.bg || g != tc.bg || b != tc.bg {
				t.Errorf("tooltip fill = (%d,%d,%d), want %#x", r, g, b, tc.bg)
			}
			// Left border: 10% of the foreground over the fill.
			if r, g, b := tooltipPixel(t, tt, tip.X, midY); absInt(int(r)-int(tc.border)) > 1 || r != g || g != b {
				t.Errorf("tooltip border = (%d,%d,%d), want ~%d gray", r, g, b, tc.border)
			}
			// No shadow: the strip left of the hint stays the page.
			for x := tip.X - 6; x < tip.X-0.5; x += 1 {
				if r, g, b := tooltipPixel(t, tt, x, midY); r != tc.page || g != tc.page || b != tc.page {
					t.Errorf("shadow pixel at (%v,%v) = (%d,%d,%d), want page %#x", x, midY, r, g, b, tc.page)
					break
				}
			}
		})
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// TestTooltipWrapsAtReferenceMaxWidth pins max-w-[min(28rem,calc(100vw-1rem))]
// and the 1.5 line-height wrapping: 448 max at a 760 window, 384 at 400,
// and explicit newlines preserved as separate lines. The sentence repeats
// enough that the narrower viewport's extra wrapped lines survive any
// platform's text metrics.
func TestTooltipWrapsAtReferenceMaxWidth(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("This is a long tooltip sentence that should wrap at the maximum width. ", 8)
	wide := newTooltipTester(t, long, false, 760, 400, ui.Preferences{})
	hoverAnchor(t, wide)
	wideTip := settleTooltip(t, wide)
	wideText, ok := wide.Find(long)
	if !ok {
		t.Fatalf("no wrapped text; texts=%q", wide.Texts())
	}
	if !tooltipNear(wideTip.W, clientui.TooltipMaxWidth) {
		t.Errorf("wide tooltip width = %v, want %v", wideTip.W, clientui.TooltipMaxWidth)
	}
	if wideText.W > clientui.TooltipMaxWidth-22+0.05 {
		t.Errorf("text width %v exceeds the content box %v", wideText.W, clientui.TooltipMaxWidth-22)
	}
	if wideText.H <= 18 || !tooltipNear(float32(int(wideText.H/18+0.5))*18, wideText.H) {
		t.Errorf("wrapped text height = %v, want a multiple of 18 above one line", wideText.H)
	}
	if !tooltipNear(wideTip.H, wideText.H+10) {
		t.Errorf("wide tooltip height %v, want text %v + 10", wideTip.H, wideText.H)
	}

	narrow := newTooltipTester(t, long, false, 400, 400, ui.Preferences{})
	hoverAnchor(t, narrow)
	narrowTip := settleTooltip(t, narrow)
	if !tooltipNear(narrowTip.W, 400-clientui.TooltipViewportInset) {
		t.Errorf("narrow tooltip width = %v, want %v", narrowTip.W, 400-clientui.TooltipViewportInset)
	}
	if narrowTip.H <= wideTip.H {
		t.Errorf("narrow tooltip height %v not greater than wide %v", narrowTip.H, wideTip.H)
	}

	multiline := newTooltipTester(t, "Line one\nLine two", false, 760, 400, ui.Preferences{})
	hoverAnchor(t, multiline)
	multiTip := settleTooltip(t, multiline)
	multiText, ok := multiline.Find("Line one\nLine two")
	if !ok {
		t.Fatalf("no multiline text; texts=%q", multiline.Texts())
	}
	if !tooltipNear(multiText.H, 36) || !tooltipNear(multiTip.H, 46) {
		t.Errorf("two-line text height = %v (tooltip %v), want 36 (46)", multiText.H, multiTip.H)
	}
}

// TestTooltipTextFollowsPreferenceScale keeps the hint readable under the
// user's text scale without touching padding or border.
func TestTooltipTextFollowsPreferenceScale(t *testing.T) {
	t.Parallel()
	tt := newTooltipTester(t, "Scaled", false, 400, 240, ui.Preferences{TextScale: 2})
	hoverAnchor(t, tt)
	tip := settleTooltip(t, tt)
	text, ok := tt.Find("Scaled")
	if !ok {
		t.Fatalf("no text; texts=%q", tt.Texts())
	}
	// 12px * 2 = 24, at 1.5 line height = 36; the 4/4 padding and 1/1
	// border stay put: 46 high.
	if !tooltipNear(text.H, 36) || !tooltipNear(tip.H, 46) {
		t.Errorf("scaled text height = %v, tooltip height = %v, want 36 and 46", text.H, tip.H)
	}
}

// TestTooltipEntersAsReference checks the 150ms enter: 95% scale (zoom-in-95),
// transparent (fade-in-0), 8 DIP below its place toward the trigger
// (slide-in-from-bottom-2), scaling from the edge nearest the trigger
// (AttachedOrigin), then resting at full size and opacity.
func TestTooltipEntersAsReference(t *testing.T) {
	t.Parallel()
	tt := newTooltipTester(t, "Open settings", false, 400, 240, ui.Preferences{})
	anchor := hoverAnchor(t, tt)
	tt.Advance(tooltipTestDelay)
	// The first frame the hint shows is the start of its enter.
	first, ok := tt.AccessByRole(ui.RoleTooltip, "")
	if !ok {
		t.Fatalf("no tooltip at its delay; texts=%q", tt.Texts())
	}
	final := anchor.X + anchor.W/2
	if center := first.Bounds.X + first.Bounds.W/2; !tooltipNear(center, final) {
		t.Errorf("first frame center = %v, want anchor center %v (scaled from AttachedOrigin)", center, final)
	}
	if r, g, b := tooltipPixel(t, tt, first.Bounds.X+4, first.Bounds.Y+first.Bounds.H/2); r != 0xf8 || g != 0xf8 || b != 0xf8 {
		t.Errorf("first frame pixel = (%d,%d,%d), want transparent page #f8f8f8", r, g, b)
	}
	tt.Advance(clientui.TooltipEnterDuration)
	tt.Frame()
	rest, ok := tt.AccessByRole(ui.RoleTooltip, "")
	if !ok {
		t.Fatal("tooltip gone before it rested")
	}
	// The enter starts at 95% of the resting box. The resting width follows
	// the platform's text metrics, so the scale is asserted against the box
	// this run measured, and only the height's 28 is a constant.
	if !tooltipNear(first.Bounds.W, rest.Bounds.W*clientui.TooltipEnterScale) || !tooltipNear(first.Bounds.H, rest.Bounds.H*clientui.TooltipEnterScale) {
		t.Errorf("first frame bounds = %+v, want 95%% scale of the resting box %+v", first.Bounds, rest.Bounds)
	}
	if !tooltipNear(rest.Bounds.H, 28) {
		t.Errorf("resting height = %v, want 28", rest.Bounds.H)
	}
	if r, g, b := tooltipPixel(t, tt, rest.Bounds.X+4, rest.Bounds.Y+rest.Bounds.H/2); r != 0xf0 || g != 0xf0 || b != 0xf0 {
		t.Errorf("resting fill = (%d,%d,%d), want #f0f0f0", r, g, b)
	}
}

// TestTooltipFlipsBelowNearTop keeps the 2 DIP offset and the reference's
// mirrored slide when the trigger is at the window's top edge.
func TestTooltipFlipsBelowNearTop(t *testing.T) {
	t.Parallel()
	tt := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(false))
		ui.Column(c).Padding(0, 40).Children(func() {
			b := ui.ButtonBase(c.Key("tip-anchor")).Width(80).Height(28).Label("Anchor")
			clientui.Tooltip(c, b, "Top anchor")
		})
	}, 400, 240, ui.TesterOptions{})
	tt.Frame()
	anchor := hoverAnchor(t, tt)
	tt.Advance(tooltipTestDelay)
	first, ok := tt.AccessByRole(ui.RoleTooltip, "")
	if !ok {
		t.Fatalf("no tooltip at its delay; texts=%q", tt.Texts())
	}
	tt.Advance(clientui.TooltipEnterDuration)
	tt.Advance(50 * time.Millisecond)
	tt.Frame()
	rest, ok := tt.AccessByRole(ui.RoleTooltip, "")
	if !ok {
		t.Fatal("tooltip gone before it rested")
	}
	if !tooltipNear(rest.Bounds.Y-(anchor.Y+anchor.H), clientui.TooltipOffset) {
		t.Errorf("flipped tooltip top %v is %v below anchor bottom %v, want %v", rest.Bounds.Y, rest.Bounds.Y-(anchor.Y+anchor.H), anchor.Y+anchor.H, clientui.TooltipOffset)
	}
	// Flipped below, Enter's +8 Y mirrors to -8: the first frame starts
	// above its resting place, toward the anchor.
	if !tooltipNear(first.Bounds.Y, rest.Bounds.Y-clientui.TooltipEnterOffset) {
		t.Errorf("first frame top = %v, want resting top %v - %v", first.Bounds.Y, rest.Bounds.Y, clientui.TooltipEnterOffset)
	}
}

// TestTooltipFocusAndDisabledUseSameLook covers the two non-hover triggers
// that share TooltipBase: keyboard focus and a disabled anchor.
func TestTooltipFocusAndDisabledUseSameLook(t *testing.T) {
	t.Parallel()
	tt := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(false))
		ui.Column(c).Padding(80, 40).Gap(20).Children(func() {
			first := ui.ButtonBase(c.Key("focus-anchor")).Width(80).Height(28).Label("First")
			clientui.Tooltip(c, first, "Focused hint")
			second := ui.ButtonBase(c.Key("disabled-anchor")).Width(80).Height(28).Label("Disabled").Disabled(true)
			clientui.Tooltip(c, second, "Disabled hint")
		})
	}, 400, 240, ui.TesterOptions{})
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	focusTip, ok := tt.AccessByRole(ui.RoleTooltip, "")
	if !ok || !tt.HasText("Focused hint") {
		t.Fatalf("keyboard focus shows no tooltip; texts=%q", tt.Texts())
	}
	tt.Advance(clientui.TooltipEnterDuration)
	tt.Advance(50 * time.Millisecond)
	tt.Frame()
	focusTip, ok = tt.AccessByRole(ui.RoleTooltip, "")
	if !ok {
		t.Fatal("focus tooltip gone before it rested")
	}
	if !tooltipNear(focusTip.Bounds.H, 28) {
		t.Errorf("focus tooltip height = %v, want 28", focusTip.Bounds.H)
	}
	if r, g, b := tooltipPixel(t, tt, focusTip.Bounds.X+4, focusTip.Bounds.Y+focusTip.Bounds.H/2); r != 0xf0 || g != 0xf0 || b != 0xf0 {
		t.Errorf("focus tooltip fill = (%d,%d,%d), want #f0f0f0", r, g, b)
	}
	// Move off the focused element so the disabled anchor's hint takes over.
	// The pointer has to arrive after the focus did, or the focus keeps
	// the tip (MyGo shows whichever came last).
	tt.Advance(500 * time.Millisecond)
	tt.Move(390, 230)
	tt.Frame()
	disabled, ok := tt.Access("Disabled")
	if !ok {
		t.Fatal("no disabled anchor in the accessible tree")
	}
	tt.Move(disabled.Bounds.X+disabled.Bounds.W/2, disabled.Bounds.Y+disabled.Bounds.H/2)
	tip := settleTooltip(t, tt)
	if !tt.HasText("Disabled hint") {
		t.Fatalf("disabled anchor shows no tooltip; texts=%q", tt.Texts())
	}
	if !tooltipNear(tip.H, 28) {
		t.Errorf("disabled tooltip height = %v, want 28", tip.H)
	}
	if r, g, b := tooltipPixel(t, tt, tip.X+4, tip.Y+tip.H/2); r != 0xf0 || g != 0xf0 || b != 0xf0 {
		t.Errorf("disabled tooltip fill = (%d,%d,%d), want #f0f0f0", r, g, b)
	}
}

// TestTooltipColorsMatchZaiTokens protects the theme tokens independently
// of rendering: Zai Light #f0f0f0/#0d0d0d, Zai Dark #2b2b2b/#f8f8f8.
func TestTooltipColorsMatchZaiTokens(t *testing.T) {
	t.Parallel()
	if clientui.TooltipSurface(clientui.LightTheme()) != ui.Hex("#f0f0f0") ||
		clientui.TooltipForeground(clientui.LightTheme()) != ui.Hex("#0d0d0d") {
		t.Error("light tooltip colors drifted from Zai Light")
	}
	if clientui.TooltipSurface(clientui.DarkTheme()) != ui.Hex("#2b2b2b") ||
		clientui.TooltipForeground(clientui.DarkTheme()) != ui.Hex("#f8f8f8") {
		t.Error("dark tooltip colors drifted from Zai Dark")
	}
	if clientui.LightTheme().Inverse != clientui.TooltipSurface(clientui.LightTheme()) ||
		clientui.LightTheme().InverseText != clientui.TooltipForeground(clientui.LightTheme()) ||
		clientui.DarkTheme().Inverse != clientui.TooltipSurface(clientui.DarkTheme()) ||
		clientui.DarkTheme().InverseText != clientui.TooltipForeground(clientui.DarkTheme()) {
		t.Error("the theme inverse no longer matches the tooltip tokens")
	}
}

// TestTooltipStylesMarkdownLinks keeps assistant prose link hints on the
// same ZCode tooltip style instead of MyGo's default dark hint.
func TestTooltipStylesMarkdownLinks(t *testing.T) {
	t.Parallel()
	tt := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(false))
		ui.Column(c).Padding(40).Children(func() {
			opts := clientui.TranscriptMarkdown(c)
			markdown.View(c, "See [Example](https://example.com) for details.", &opts)
		})
	}, 480, 240, ui.TesterOptions{})
	tt.Frame()
	link, ok := tt.Find("Example")
	if !ok {
		t.Fatalf("no markdown link; texts=%q", tt.Texts())
	}
	tt.Move(link.X+link.W/2, link.Y+link.H/2)
	tt.Advance(tooltipTestDelay)
	tt.Advance(clientui.TooltipEnterDuration)
	tt.Advance(50 * time.Millisecond)
	tt.Frame()
	tip, ok := tt.AccessByRole(ui.RoleTooltip, "")
	if !ok || !tt.HasText("https://example.com") {
		t.Fatalf("no markdown link tooltip; texts=%q", tt.Texts())
	}
	if !tooltipNear(tip.Bounds.H, 28) {
		t.Errorf("link tooltip height = %v, want 28", tip.Bounds.H)
	}
	if r, g, b := tooltipPixel(t, tt, tip.Bounds.X+4, tip.Bounds.Y+tip.Bounds.H/2); r != 0xf0 || g != 0xf0 || b != 0xf0 {
		t.Errorf("link tooltip fill = (%d,%d,%d), want #f0f0f0", r, g, b)
	}
}
