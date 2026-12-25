package ui

import (
	"image/color"
	"math"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The skills and commands list rows' hover surface: one rounded fill per row
// inset 8 DIP from the card edges and dividers, with breathing room around
// the content instead of a rectangle flush on the middle text button.

// settingsRowButton finds a row's middle button by exact accessible name
// (skills) or by a substring of its derived text label (commands).
func settingsRowButton(t *testing.T, tt *ui.Tester, exactName, containsText string) ui.Rect {
	t.Helper()
	if exactName != "" {
		info, ok := tt.AccessByRole(ui.RoleButton, exactName)
		if !ok || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
			t.Fatalf("row button %q not visible: %+v (%v)", exactName, info, ok)
		}
		return info.Bounds
	}
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && strings.Contains(info.Name, containsText) {
			if info.Bounds.W > 0 && info.Bounds.H > 0 {
				return info.Bounds
			}
		}
	}
	t.Fatalf("no visible button containing %q", containsText)
	return ui.Rect{}
}

func nearColor(a, b color.RGBA, tol uint8) bool {
	diff := func(x, y uint8) int { return int(math.Abs(float64(x) - float64(y))) }
	return diff(a.R, b.R) <= int(tol) && diff(a.G, b.G) <= int(tol) && diff(a.B, b.B) <= int(tol)
}

// assertRowHoverInset measures the painted hover fill around one row from its
// middle button's bounds. tileSize and cellGap describe the leading icon seat
// to the button's left, so the row's content left edge is b.X-(tileSize+cellGap).
// It moves the pointer onto the leading icon seat (outside the middle text
// button) to prove the whole row shares one hover fill, asserts the button
// itself never moves, and checks the fill's inner breathing room and outer
// margins to the dividers above and below.
func assertRowHoverInset(t *testing.T, tt *ui.Tester, findButton func() ui.Rect, tileSize, cellGap float32) {
	t.Helper()
	b := findButton()
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 840.0
	toPx := func(dip float32) int { return int(math.Round(float64(dip * scale))) }

	contentLeft := b.X - (tileSize + cellGap)
	centerY := b.Y + b.H/2
	// In the child-free strip between the card's left edge (contentLeft-16)
	// and the content's left edge: [contentLeft-16, contentLeft-8) is the
	// outer margin and [contentLeft-8, contentLeft) is inside the fill.
	innerX := toPx(contentLeft - 4)
	outerX := toPx(contentLeft - 12)
	centerYPx := toPx(centerY)

	// Idle baseline: pointer well away from the list.
	tt.Move(4, 4)
	tt.Frame()
	img = tt.Image()
	baselineInner := img.RGBAAt(innerX, centerYPx)
	baselineOuter := img.RGBAAt(outerX, centerYPx)
	if !nearColor(baselineInner, baselineOuter, 2) {
		t.Fatalf("idle left-strip probes should both be plain card surface: inner %v outer %v", baselineInner, baselineOuter)
	}

	// Hover over the leading icon tile — outside the text button.
	tt.Move(contentLeft+tileSize/2, centerY)
	tt.Frame()
	img = tt.Image()

	after := findButton()
	if math.Abs(float64(after.X-b.X)) > 0.01 || math.Abs(float64(after.Y-b.Y)) > 0.01 ||
		math.Abs(float64(after.W-b.W)) > 0.01 || math.Abs(float64(after.H-b.H)) > 0.01 {
		t.Errorf("hover moved the row's content button: before %+v after %+v", b, after)
	}

	fillPixel := img.RGBAAt(innerX, centerYPx)
	if nearColor(fillPixel, baselineInner, 6) {
		t.Fatalf("hovering the icon tile did not light the row fill at the left strip: got %v, idle %v", fillPixel, baselineInner)
	}
	if outer := img.RGBAAt(outerX, centerYPx); !nearColor(outer, baselineOuter, 4) {
		t.Errorf("the 8 DIP outer margin strip left of the hover fill was painted over: got %v, idle %v", outer, baselineOuter)
	}

	// Horizontal fill left edge along the mid-height scanline (no children in
	// this strip): the left edge must sit contentLeft-8 ±1 DIP, i.e. an 8 DIP
	// inner gap to the icon and an 8 DIP outer margin to the card's left edge.
	leftEdgePx := -1
	for x := toPx(contentLeft - 14); x <= toPx(contentLeft); x++ {
		if nearColor(img.RGBAAt(x, centerYPx), fillPixel, 6) {
			leftEdgePx = x
			break
		}
	}
	if leftEdgePx < 0 {
		t.Fatal("could not find the hover fill's left edge in the left strip")
	}
	innerGapLeft := contentLeft - float32(leftEdgePx)/scale
	if math.Abs(float64(innerGapLeft-clientui.SettingsListHoverPadX)) > 1.0 {
		t.Errorf("fill's left inner gap to content = %.2f DIP, want %.0f (±1)", innerGapLeft, clientui.SettingsListHoverPadX)
	}
	outerGapLeft := float32(leftEdgePx)/scale - (contentLeft - clientui.SettingsRowInsetX)
	if math.Abs(float64(outerGapLeft-8)) > 1.0 {
		t.Errorf("fill's left outer margin to card edge = %.2f DIP, want 8 (±1)", outerGapLeft)
	}
	if p := img.RGBAAt(toPx(contentLeft-1), centerYPx); !nearColor(p, fillPixel, 10) {
		t.Errorf("expected fill 1 DIP left of content, got %v", p)
	}

	// Vertical extent of the fill down the inner left strip (column innerX).
	isFill := func(y int) bool { return nearColor(img.RGBAAt(innerX, y), fillPixel, 6) }
	if !isFill(centerYPx) {
		t.Fatal("center pixel of the left strip is not on the fill")
	}
	topPx, botPx := centerYPx, centerYPx+1
	for topPx > 0 && isFill(topPx-1) {
		topPx--
	}
	for botPx < img.Bounds().Dy()-1 && isFill(botPx) {
		botPx++
	}
	topDip, botDip := float32(topPx)/scale, float32(botPx)/scale

	// The fill must clear the middle button's top and bottom by at least
	// 4 DIP (allowing ~1.5 DIP of corner-curve/rounding tolerance). Flush-on-text
	// hover gave 0 DIP here.
	if aboveBtn := b.Y - topDip; aboveBtn < clientui.SettingsListHoverPadY-1.5 {
		t.Errorf("fill extends only %.2f DIP above the text button, want ~%.0f", aboveBtn, clientui.SettingsListHoverPadY)
	}
	if belowBtn := botDip - (b.Y + b.H); belowBtn < clientui.SettingsListHoverPadY-1.5 {
		t.Errorf("fill extends only %.2f DIP below the text button, want ~%.0f", belowBtn, clientui.SettingsListHoverPadY)
	}

	// Dividers above and below must be separated from the fill by their outer
	// margin (~8 DIP) of pure card surface, never touching the fill.
	divAbovePx := -1
	for y := topPx - 1; y >= toPx(b.Y-40) && y >= 0; y-- {
		if !nearColor(img.RGBAAt(innerX, y), baselineInner, 4) {
			divAbovePx = y
			break
		}
	}
	if divAbovePx < 0 {
		t.Fatal("did not find the row's top divider above the hover fill")
	}
	aboveGap := topDip - (float32(divAbovePx)+1)/scale
	if aboveGap < 5.5 || aboveGap > 10.5 {
		t.Errorf("gap from top divider to hover fill = %.2f DIP, want ~8 (5.5..10.5 window)", aboveGap)
	}

	divBelowPx := -1
	for y := botPx; y <= toPx(b.Y+b.H+40) && y < img.Bounds().Dy(); y++ {
		if !nearColor(img.RGBAAt(innerX, y), baselineInner, 4) {
			divBelowPx = y
			break
		}
	}
	if divBelowPx < 0 {
		t.Fatal("did not find the row's bottom divider below the hover fill")
	}
	belowGap := float32(divBelowPx)/scale - botDip
	if belowGap < 5.5 || belowGap > 10.5 {
		t.Errorf("gap from hover fill to bottom divider = %.2f DIP, want ~8 (5.5..10.5 window)", belowGap)
	}

	// Moving the pointer onto the middle text button itself lights the exact
	// same single fill at the same place (no nested second rectangle).
	tt.Move(b.X+b.W/2, centerY)
	tt.Frame()
	img = tt.Image()
	if p := img.RGBAAt(innerX, centerYPx); !nearColor(p, fillPixel, 4) {
		t.Errorf("hovering the text button changed the row fill at the left strip: %v vs %v", p, fillPixel)
	}
}

// TestSkillRowHoverPaintsOneInsetRowSurface protects the Skills list's hover
// shape: one row-wide rounded fill inset 8 DIP from card edges and dividers
// with 8/4 DIP breathing room around content, rather than a fill flush on the
// middle text block.
func TestSkillRowHoverPaintsOneInsetRowSurface(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openSkillsSettings(t, h)
	// The second row ("archived") has a divider both above and below it.
	assertRowHoverInset(t, tt, func() ui.Rect {
		return settingsRowButton(t, tt, "Skill archived details", "")
	}, skillAvatarSize, skillRowGap)
}

// TestCommandRowHoverPaintsOneInsetRowSurface protects the Commands list's
// matching hover shape, and keeps non-editable rows from painting a hover
// fill they cannot act on.
func TestCommandRowHoverPaintsOneInsetRowSurface(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openCommandsSettings(t, h)
	// "archived" is the second global file command: editable, with a divider
	// on each side.
	assertRowHoverInset(t, tt, func() ui.Rect {
		return settingsRowButton(t, tt, "", "/archived")
	}, 36, clientui.Space12)

	// The configuration-listed "note" row is not editable: hovering its icon
	// or text must not paint a hover fill in the row's left strip.
	nb := settingsRowButton(t, tt, "", "/note")
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 840.0
	probeX := int(math.Round(float64((nb.X - 36 - clientui.Space12 - 4) * scale)))
	probeY := int(math.Round(float64((nb.Y + nb.H/2) * scale)))
	tt.Move(4, 4)
	tt.Frame()
	idle := tt.Image().RGBAAt(probeX, probeY)
	for _, hoverX := range []float32{nb.X - 36 - clientui.Space12 + 18, nb.X + nb.W/2} {
		tt.Move(hoverX, nb.Y+nb.H/2)
		tt.Frame()
		if got := tt.Image().RGBAAt(probeX, probeY); !nearColor(got, idle, 4) {
			t.Errorf("non-editable command row painted a hover fill when hovering x=%.1f: got %v, idle %v", hoverX, got, idle)
		}
	}
}
