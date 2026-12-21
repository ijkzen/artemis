package mobileui

import (
	"fmt"
	"image"
	"os"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// TestMobileComposerPrimaryBadgeKeepsTouchTarget protects CMP-07, A11Y-03 and
// §4.3 together: the composer's icon action paints a 28×28 badge (ZCode
// button.tsx icon-md `size-7`, matching the desktop composer) with no border
// and no 44×44 fill, while its hit target and accessibility bounds stay 44×44
// and respond to touches and clicks in the outer margin.
func TestMobileComposerPrimaryBadgeKeepsTouchTarget(t *testing.T) {
	for _, dark := range []bool{false, true} {
		t.Run(map[bool]string{false: "light", true: "dark"}[dark], func(t *testing.T) {
			th := clientui.ThemeFor(dark)
			var (
				clicks   int
				disabled bool
				spinner  bool
			)
			tt := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(th)
				ui.Box(c).Size(120, 120).Background(clientui.InputSurface(th)).Center().Children(func() {
					if mobileComposerIconAction(c, "primary-send", "Send", "Send", disabled, mobileComposerBadge{
						icon: icons.ArrowUp, iconSize: 16, iconTint: th.AccentText,
						bg: th.Accent, hoverBg: th.AccentHover, pressBg: th.AccentPressed,
						spinner: spinner,
					}) {
						clicks++
					}
				})
			}, 120, 120)
			tt.Frame()

			info, ok := accessButtonNamed(tt, "Send")
			if !ok {
				t.Fatalf("Send button missing from accessibility tree: %+v", tt.AccessAll())
			}
			b := info.Bounds
			if b.W != 44 || b.H != 44 {
				t.Fatalf("touch target = %+v, want exact 44x44 (CMP-07, A11Y-03)", b)
			}
			cx, cy := b.X+b.W/2, b.Y+b.H/2

			t.Run("idle painted badge is 28x28 centered with opaque accent", func(t *testing.T) {
				assertBadgeSpanAndMargin(t, tt, b, clientui.InputSurface(th))
				for _, dx := range []float32{-11, 11} {
					if got := rgbaAt(tt.Image(), int(cx+dx), int(cy)); got != rgba8(th.Accent) {
						t.Errorf("badge fill at (%v,%v) = %v, want exact Accent %v", cx+dx, cy, got, rgba8(th.Accent))
					}
				}
			})

			t.Run("hover paints AccentHover on the badge", func(t *testing.T) {
				tt.Move(b.X+3, cy)
				tt.Frame()
				if got := rgbaAt(tt.Image(), int(cx-11), int(cy)); got != rgba8(th.AccentHover) {
					t.Errorf("hovered badge pixel = %v, want exact AccentHover %v", got, rgba8(th.AccentHover))
				}
				tt.Move(2, 2)
				tt.Frame()
				if got := rgbaAt(tt.Image(), int(cx-11), int(cy)); got != rgba8(th.Accent) {
					t.Errorf("unhovered badge pixel = %v, want Accent %v", got, rgba8(th.Accent))
				}
			})

			t.Run("taps and press feedback reach the outer margin", func(t *testing.T) {
				marginX := b.X + 3
				tt.ClickAt(marginX, cy)
				tt.Frame()
				if clicks != 1 {
					t.Fatalf("click in outer 44pt margin gave clicks=%d, want 1", clicks)
				}
				tt.FingerDown(marginX, cy)
				tt.Frame()
				if got := rgbaAt(tt.Image(), int(cx-11), int(cy)); got != rgba8(th.AccentPressed) {
					t.Errorf("pressed badge pixel = %v, want exact AccentPressed %v", got, rgba8(th.AccentPressed))
				}
				tt.FingerUp(marginX, cy)
				tt.Frame()
				if clicks != 2 {
					t.Fatalf("touch tap in outer 44pt margin gave clicks=%d, want 2", clicks)
				}
			})

			t.Run("disabled ignores taps and keeps 44pt target", func(t *testing.T) {
				disabled = true
				tt.Frame()
				before := clicks
				tt.ClickAt(cx, cy)
				tt.ClickAt(b.X+3, cy)
				tt.Frame()
				if clicks != before {
					t.Errorf("disabled action fired %d clicks, want 0", clicks-before)
				}
				info, ok := accessButtonNamed(tt, "Send")
				if !ok || info.Bounds.W != 44 || info.Bounds.H != 44 {
					t.Errorf("disabled touch target = %+v (found %v), want 44x44", info.Bounds, ok)
				}
			})

			t.Run("sending spinner stays inside the 28pt badge", func(t *testing.T) {
				spinner = true
				tt.Frame()
				surface := rgba8(clientui.InputSurface(th))
				img := tt.Image()
				if got := rgbaAt(img, int(b.X)+2, int(cy)); got != surface {
					t.Errorf("spinner outer margin = %v, want input surface %v", got, surface)
				}
				// Spokes draw at the icon's center line; the badge's own left
				// strip stays non-surface even under disabled dimming.
				if rgbaAt(img, int(cx-11), int(cy)) == surface {
					t.Errorf("spinner badge left strip matches surface, badge missing")
				}
				spoke := false
				for y := int(cy - 6); y <= int(cy+6) && !spoke; y++ {
					for x := int(cx - 6); x <= int(cx+6); x++ {
						if rgbaAt(img, x, y) != rgbaAt(img, int(cx-11), int(cy)) {
							spoke = true
							break
						}
					}
				}
				if !spoke {
					t.Errorf("no spinner spoke pixels found inside the badge")
				}
				spinner = false
				disabled = false
			})
		})
	}
}

// TestMobileComposerStopBadgeIsVisible protects §4.3 / SHP-01 and ZCode's
// secondary stop look (ConversationComposer.tsx:2844 `variant="secondary"
// size="icon-md"`): stop paints a visible 28×28 neutral badge without a border
// inside its 44×44 touch target, not a faint surfaceless glyph.
func TestMobileComposerStopBadgeIsVisible(t *testing.T) {
	for _, dark := range []bool{false, true} {
		th := clientui.ThemeFor(dark)
		tt := ui.NewTester(func(c *ui.Context) {
			c.SetTheme(th)
			ui.Box(c).Size(120, 120).Background(clientui.InputSurface(th)).Center().Children(func() {
				mobileComposerIconAction(c, "primary-stop", "Stop", "Stop", false, mobileComposerBadge{
					icon: icons.Square, iconSize: 14, iconTint: th.Text,
					bg: th.SurfaceHover, hoverBg: th.SurfacePressed, pressBg: th.SurfacePressed,
				})
			})
		}, 120, 120)
		tt.Frame()
		info, ok := accessButtonNamed(tt, "Stop")
		if !ok || info.Bounds.W != 44 || info.Bounds.H != 44 {
			t.Fatalf("%v: Stop touch target = %+v (found %v), want 44x44", dark, info.Bounds, ok)
		}
		assertBadgeSpanAndMargin(t, tt, info.Bounds, clientui.InputSurface(th))
		// 11 DIPs below the touch target's top (3 inside the badge) sits above
		// the 14 DIP square icon, on pure badge fill.
		fillPt := rgbaAt(tt.Image(), int(info.Bounds.X+info.Bounds.W/2), int(info.Bounds.Y)+11)
		surface := rgba8(clientui.InputSurface(th))
		if fillPt == surface {
			t.Errorf("%v: stop badge fill = surface %v, invisible against the well", dark, surface)
		}
	}
}

// TestMobileComposerActionRowTouchTargets protects A11Y-03, A11Y-06 and LAY-07
// in the real shell: every state of the composer action row (disabled send,
// send, stop, steer + queue-send, sending) keeps >=44x44 targets that never
// overlap or leave the window across review widths, themes and 200% text.
func TestMobileComposerActionRowTouchTargets(t *testing.T) {
	type state struct {
		name    string
		running bool
		prompt  string
		sending bool
		want    []string
	}
	states := []state{
		{name: "idle-empty", prompt: "", want: []string{"Send"}},
		{name: "idle-draft", prompt: "ship it", want: []string{"Send"}},
		{name: "running-empty", running: true, prompt: "", want: []string{"Stop"}},
		{name: "running-draft", running: true, prompt: "also run tests", want: []string{"Steer", "Queue message"}},
		{name: "sending", prompt: "sending", sending: true, want: []string{"Sending…"}},
	}
	for _, tc := range states {
		t.Run(tc.name, func(t *testing.T) {
			h := newMobileHarness(t)
			if !tc.running {
				h.m.openDraft(wireWorkspace)
			}
			h.m.composer.setPrompt(tc.prompt)
			h.m.composer.sending = tc.sending
			h.m.composer.actions.Attach = func(func([]AttachedFile)) {}
			h.m.composer.actions.ContextUsage = func() clientui.ContextUsageInfo {
				return clientui.ContextUsageInfo{Used: 12000, Limit: 200000}
			}

			for _, size := range [][3]any{
				{320, false, float32(1)}, {320, true, float32(1)},
				{390, false, float32(1)}, {390, true, float32(1)},
				{768, false, float32(1)}, {768, true, float32(1)},
				{320, false, float32(2)}, {320, true, float32(2)},
			} {
				width := size[0].(int)
				dark := size[1].(bool)
				scale := size[2].(float32)
				h.tt.SetSize(width, 844)
				h.tt.SetDark(dark)
				h.tt.SetPreferences(ui.Preferences{TextScale: scale, ReduceMotion: true})
				h.tt.Frame()

				var boxes []ui.Rect
				for _, label := range []string{"Add attachment", "Agent: ", "Context: ", "Model: "} {
					if info, ok := findButtonByPrefix(t, h.tt, label); ok {
						boxes = append(boxes, info.Bounds)
						assertTouchBox(t, width, label, info.Bounds)
					}
				}
				for _, label := range tc.want {
					info, ok := findButtonByPrefix(t, h.tt, label)
					if !ok {
						t.Fatalf("%dx%d dark=%v scale=%.0f: button %q missing", width, 844, dark, scale, label)
					}
					assertTouchBox(t, width, label, info.Bounds)
					boxes = append(boxes, info.Bounds)
				}
				for i := range boxes {
					for j := i + 1; j < len(boxes); j++ {
						if rectsOverlap(boxes[i], boxes[j]) {
							t.Errorf("%d-wide dark=%v scale=%.0f: buttons overlap: %+v vs %+v",
								width, dark, scale, boxes[i], boxes[j])
						}
					}
				}
			}
		})
	}
}

// TestMobileComposerQueueButtonsKeepEightPointGap protects A11Y-03's 8-DIP
// minimum separation between the adjacent Steer and queue-send touch targets
// while a run holds a non-empty draft.
func TestMobileComposerQueueButtonsKeepEightPointGap(t *testing.T) {
	h := newMobileHarness(t)
	h.m.composer.setPrompt("queue behind this")
	h.tt.SetSize(320, 844)
	h.tt.Frame()

	steer, ok := findButtonByPrefix(t, h.tt, "Steer")
	if !ok {
		t.Fatal("Steer button missing")
	}
	send, ok := findButtonByPrefix(t, h.tt, "Queue message")
	if !ok {
		t.Fatal("Queue message button missing")
	}
	if gap := send.Bounds.X - (steer.Bounds.X + steer.Bounds.W); gap < 8 {
		t.Errorf("Steer -> Queue message gap = %.2f, want >= 8 (A11Y-03)", gap)
	}
	if send.Bounds.W != 44 || send.Bounds.H != 44 {
		t.Errorf("Queue message target = %+v, want 44x44", send.Bounds)
	}
}

// TestSnapshotMobileComposerActionsReview renders the composer action row's
// states across review widths and themes for the DESIGN.md §10.1 review.
func TestSnapshotMobileComposerActionsReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	nameTheme := map[bool]string{false: "light", true: "dark"}

	idle := newMobileHarness(t)
	idle.m.composer.actions.Attach = func(func([]AttachedFile)) {}
	idle.m.openDraft(wireWorkspace)
	idle.tt.Frame()
	for _, width := range []int{320, 390, 768} {
		for _, dark := range []bool{false, true} {
			idle.tt.SetSize(width, 844)
			idle.tt.SetDark(dark)
			idle.tt.Frame()
			writeMobileSnapshot(t, dir, fmt.Sprintf("mobile-composer-empty-%d-%s.png", width, nameTheme[dark]), idle.tt)

			idle.m.composer.setPrompt("Fix the flaky reconnect test")
			idle.tt.Frame()
			writeMobileSnapshot(t, dir, fmt.Sprintf("mobile-composer-send-%d-%s.png", width, nameTheme[dark]), idle.tt)
			idle.m.composer.setPrompt("")
		}
	}

	idle.tt.SetSize(320, 844)
	idle.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	idle.m.composer.setPrompt("Fix the flaky reconnect test")
	for _, dark := range []bool{false, true} {
		idle.tt.SetDark(dark)
		for range 4 {
			idle.tt.Advance(50 * time.Millisecond)
			idle.tt.Frame()
		}
		writeMobileSnapshot(t, dir, fmt.Sprintf("mobile-composer-send-320-text-200-%s.png", nameTheme[dark]), idle.tt)
	}
	idle.tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	idle.m.composer.sending = true
	idle.m.composer.setPrompt("")
	idle.tt.SetDark(false)
	idle.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-composer-sending-320-light.png", idle.tt)
	idle.tt.SetDark(true)
	idle.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-composer-sending-320-dark.png", idle.tt)

	running := newMobileHarness(t)
	running.m.composer.actions.Attach = func(func([]AttachedFile)) {}
	running.tt.SetSize(320, 844)
	for _, dark := range []bool{false, true} {
		running.tt.SetDark(dark)
		running.tt.Frame()
		writeMobileSnapshot(t, dir, fmt.Sprintf("mobile-composer-stop-320-%s.png", nameTheme[dark]), running.tt)
	}
	running.m.composer.setPrompt("Also run the unit tests")
	for _, dark := range []bool{false, true} {
		running.tt.SetDark(dark)
		running.tt.Frame()
		writeMobileSnapshot(t, dir, fmt.Sprintf("mobile-composer-queue-320-%s.png", nameTheme[dark]), running.tt)
	}
	running.m.composer.actions.ContextUsage = func() clientui.ContextUsageInfo {
		return clientui.ContextUsageInfo{Used: 12000, Limit: 200000}
	}
	running.tt.SetSize(320, 844)
	for _, dark := range []bool{false, true} {
		running.tt.SetDark(dark)
		running.tt.Frame()
		writeMobileSnapshot(t, dir, fmt.Sprintf("mobile-composer-queue-crowded-320-%s.png", nameTheme[dark]), running.tt)
	}
}

func accessButtonNamed(tt *ui.Tester, name string) (ui.AccessInfo, bool) {
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && info.Name == name {
			return info, true
		}
	}
	return ui.AccessInfo{}, false
}

func assertTouchBox(t *testing.T, width int, label string, b ui.Rect) {
	t.Helper()
	if b.W < 44 || b.H < 44 {
		t.Errorf("%s target = %+v, want at least 44x44 (A11Y-03)", label, b)
	}
	if b.X < 0 || b.X+b.W > float32(width) {
		t.Errorf("%s target %+v leaves %.0f-wide window (LAY-07)", label, b, float32(width))
	}
}

func rectsOverlap(a, b ui.Rect) bool {
	return a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

// assertBadgeSpanAndMargin measures the painted badge along its center line:
// non-surface pixels must span exactly 28 DIPs centered in the 44 DIP touch
// target, and the outer ring inside the touch box must be pure well surface.
func assertBadgeSpanAndMargin(t *testing.T, tt *ui.Tester, b ui.Rect, surface ui.Color) {
	t.Helper()
	cx, cy := b.X+b.W/2, b.Y+b.H/2
	img := tt.Image()
	wantSurface := rgba8(surface)
	for _, pt := range [][2]float32{
		{b.X + 2, cy}, {b.X + b.W - 2, cy}, {cx, b.Y + 2}, {cx, b.Y + b.H - 2},
	} {
		if got := rgbaAt(img, int(pt[0]), int(pt[1])); got != wantSurface {
			t.Errorf("outer margin pixel (%v,%v) = %v, want exact input surface %v", pt[0], pt[1], got, wantSurface)
		}
	}
	y := int(cy)
	left, right := -1, -1
	for x := int(b.X); x < int(b.X+b.W); x++ {
		if rgbaAt(img, x, y) != wantSurface {
			if left < 0 {
				left = x
			}
			right = x
		}
	}
	if left < 0 {
		t.Fatal("no badge painted on the center line")
	}
	if got := right - left + 1; got != 28 {
		t.Errorf("painted badge span = %d (left=%d right=%d), want exact 28", got, left, right)
	}
	if center := float32(left) + float32(right-left+1)/2; center != cx {
		t.Errorf("badge center = %v, want exact touch target center %v", center, cx)
	}
}

func rgbaAt(img *image.RGBA, x, y int) [4]uint8 {
	r, g, b, a := img.At(x, y).RGBA()
	return [4]uint8{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), uint8(a >> 8)}
}

func rgba8(c ui.Color) [4]uint8 {
	return [4]uint8{c.R, c.G, c.B, c.A}
}
