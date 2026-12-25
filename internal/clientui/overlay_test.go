package clientui_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// pixel returns the RGB channels of the tester's image at x,y.
func overlayPixel(tt *ui.Tester, x, y int) (uint8, uint8, uint8) {
	r, g, b, _ := tt.Image().At(x, y).RGBA()
	return uint8(r >> 8), uint8(g >> 8), uint8(b >> 8)
}

// panelPaintSample returns a point that sits on the dialog panel's own
// background whatever the platform's text metrics do to the layout: 14 DIP
// inside the top-left corner is within the panel's 20 DIP padding and inside
// its 10 DIP corner radius, where no content can reach. The panel's center
// cannot serve — with a tall platform font it lands on a glyph.
func panelPaintSample(p ui.Rect) (int, int) {
	return int(p.X + 14), int(p.Y + 14)
}

// TestModalAnimatesInOut protects the shared modal motion: the backdrop and
// panel fade in with the panel zooming from 95% over 100ms, Escape dismisses
// and reports it, and the dialog's copy fades out before the overlay clears.
func TestModalAnimatesInOut(t *testing.T) {
	open := false
	dismissed := false
	outside := 0
	tt := ui.NewTesterWith(func(c *ui.Context) {
		ui.Box(c).Fill().Background(ui.RGB(255, 255, 255)).Children(func() {
			if ui.ButtonBase(c.Key("outside")).Label("Outside").Children(func() {
				ui.Text(c, "Outside")
			}).Clicked() {
				outside++
			}
		})
		if !open {
			return
		}
		panel, nowDismissed := clientui.Modal(c, "probe", open, func() {
			ui.Text(c, "Dialog title").Bold()
			ui.ButtonBase(c.Key("a")).Label("A").Children(func() { ui.Text(c, "A") })
			ui.ButtonBase(c.Key("b")).Label("B").Children(func() { ui.Text(c, "B") })
		})
		dismissed = nowDismissed
		if nowDismissed {
			open = false
		}
		panel.Label("Dialog title")
	}, 320, 320, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
	tt.Frame()
	bgR, bgG, bgB := overlayPixel(tt, 4, 4)

	open = true
	tt.Frame()
	// At the first frame the enter motion starts invisible: the corner is
	// still the page and the panel has not painted yet.
	if r, g, b := overlayPixel(tt, 4, 4); r != bgR || g != bgG || b != bgB {
		t.Fatalf("backdrop painted at once: %v %v %v", r, g, b)
	}
	tt.Advance(50 * time.Millisecond)
	tt.Frame()
	mid, _, _ := overlayPixel(tt, 4, 4)
	if mid >= bgR-8 {
		t.Fatalf("backdrop is not mid-fade 50ms in: %d vs %d", mid, bgR)
	}
	tt.Advance(100 * time.Millisecond)
	tt.Frame()
	if r, _, _ := overlayPixel(tt, 4, 4); r >= bgR-60 || r > 190 {
		t.Fatalf("backdrop did not settle: %d (page %d)", r, bgR)
	}
	// The panel sits centered over the backdrop and holds focus inside it.
	panel, ok := tt.AccessByRole(ui.RoleDialog, "Dialog title")
	if !ok || panel.Bounds.W <= 0 {
		t.Fatalf("the dialog panel is missing: %q", tt.Texts())
	}
	px, py := panelPaintSample(panel.Bounds)
	if centerR, _, _ := overlayPixel(tt, px, py); centerR <= 200 {
		t.Fatalf("panel did not paint over the backdrop: %d", centerR)
	}
	tt.Key(0, ui.KeyTab)
	tt.Key(0, ui.KeyTab)
	tt.Key(0, ui.KeyTab)
	if tt.Focused("Outside") {
		t.Fatal("Tab escaped the modal to the window behind it")
	}

	tt.Key(0, ui.KeyEscape)
	if open || !dismissed {
		t.Fatalf("Escape did not dismiss: open=%v dismissed=%v", open, dismissed)
	}
	if outside != 0 {
		t.Fatalf("the modal key reached the window behind it")
	}
	if _, ok := tt.AccessByRole(ui.RoleDialog, "Dialog title"); ok {
		t.Fatal("the dismissed dialog is still in the access tree")
	}
	// The exit copy is still painted on its way out.
	tt.Frame()
	if ghostR, _, _ := overlayPixel(tt, px, py); ghostR <= 200 {
		t.Fatalf("the dialog vanished without an exit copy: %d", ghostR)
	}
	tt.Advance(150 * time.Millisecond)
	tt.Frame()
	if r, g, b := overlayPixel(tt, 4, 4); r != bgR || g != bgG || b != bgB {
		t.Fatalf("the backdrop did not clear after the exit: %v %v %v", r, g, b)
	}
}

// TestModalBackdropClickDismisses protects the modal's pointer dismissal:
// a click outside the panel closes it, while a click in the panel stays in.
func TestModalBackdropClickDismisses(t *testing.T) {
	open := false
	dismissed := false
	tt := ui.NewTesterWith(func(c *ui.Context) {
		ui.Box(c).Fill().Background(ui.RGB(255, 255, 255))
		if !open {
			return
		}
		panel, nowDismissed := clientui.Modal(c, "probe-click", open, func() {
			ui.Text(c, "Dialog body").Bold()
		})
		dismissed = nowDismissed
		if nowDismissed {
			open = false
		}
		panel.Label("Dialog body")
	}, 320, 320, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
	tt.Frame()
	open = true
	tt.Frame()
	tt.Advance(150 * time.Millisecond)
	tt.Frame()
	panel, ok := tt.AccessByRole(ui.RoleDialog, "Dialog body")
	if !ok {
		t.Fatal("the dialog did not open")
	}
	tt.ClickAt(panel.Bounds.X+panel.Bounds.W/2, panel.Bounds.Y+panel.Bounds.H/2)
	tt.Frame()
	if !open || dismissed {
		t.Fatalf("a click in the panel dismissed it: open=%v dismissed=%v", open, dismissed)
	}
	tt.ClickAt(4, 4)
	tt.Frame()
	if open || !dismissed {
		t.Fatalf("a backdrop click did not dismiss: open=%v dismissed=%v", open, dismissed)
	}
}

// TestModalReduceMotionFadesOnly protects MOT-03: with ReduceMotion the
// panel holds its full size from the first frame and only fades.
func TestModalReduceMotionFadesOnly(t *testing.T) {
	open := false
	tt := ui.NewTesterWith(func(c *ui.Context) {
		ui.Box(c).Fill().Background(ui.RGB(255, 255, 255))
		if !open {
			return
		}
		panel, _ := clientui.Modal(c, "probe-reduce", open, func() {
			ui.Text(c, "Reduced dialog").Bold()
		})
		panel.Label("Reduced dialog")
	}, 320, 320, ui.TesterOptions{
		Preferences: ui.Preferences{ReduceMotion: true},
		Now:         time.Unix(1_700_000_000, 0),
	})
	tt.Frame()
	open = true
	tt.Frame()
	start, ok := tt.AccessByRole(ui.RoleDialog, "Reduced dialog")
	if !ok {
		t.Fatal("the dialog did not open")
	}
	tt.Advance(150 * time.Millisecond)
	tt.Frame()
	settled, ok := tt.AccessByRole(ui.RoleDialog, "Reduced dialog")
	if !ok {
		t.Fatal("the dialog disappeared")
	}
	if start.Bounds.W != settled.Bounds.W || start.Bounds.H != settled.Bounds.H {
		t.Fatalf("the reduced-motion dialog shrank: %v -> %v", start.Bounds, settled.Bounds)
	}
	if start.Bounds.X != settled.Bounds.X || start.Bounds.Y != settled.Bounds.Y {
		t.Fatalf("the reduced-motion dialog moved: %v -> %v", start.Bounds, settled.Bounds)
	}
}

// TestMenuPanelAnimatesInOut protects the shared menu motion: a menu panel
// slides and scales in from its trigger, then leaves a fading copy after it
// closes.
func TestMenuPanelAnimatesInOut(t *testing.T) {
	open := false
	tt := ui.NewTesterWith(func(c *ui.Context) {
		ui.Box(c).Fill().Background(ui.RGB(255, 255, 255)).Padding(40).Children(func() {
			menu := ui.MenuBase(c.Key("menu"), &open)
			menu.Trigger.Width(80).Height(28).Label("Trigger").Children(func() { ui.Text(c, "Menu") })
			menu.Popup(func(panel ui.Element) {
				clientui.MenuPanel(c.Theme(), panel)
				panel.Width(140).Height(60).Background(ui.RGB(255, 0, 0))
				ui.Text(c, "Item")
			})
		})
	}, 320, 320, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
	tt.Frame()
	open = true
	tt.Frame()
	start, ok := tt.AccessByRole(ui.RoleMenu, "")
	if !ok {
		t.Fatal("the menu did not open")
	}
	tt.Advance(150 * time.Millisecond)
	tt.Frame()
	settled, ok := tt.AccessByRole(ui.RoleMenu, "")
	if !ok {
		t.Fatal("the menu disappeared")
	}
	if start.Bounds.W >= settled.Bounds.W {
		t.Fatalf("the menu did not scale in: start %v settled %v", start.Bounds, settled.Bounds)
	}
	if start.Bounds.Y >= settled.Bounds.Y {
		t.Fatalf("the menu did not slide from its trigger: start %v settled %v", start.Bounds, settled.Bounds)
	}
	cx, cy := int(settled.Bounds.X+settled.Bounds.W/2), int(settled.Bounds.Y+settled.Bounds.H/2)
	if r, _, _ := overlayPixel(tt, cx, cy); r < 200 {
		t.Fatalf("the menu panel is not painted: %d", r)
	}

	open = false
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleMenu, ""); ok {
		t.Fatal("the closed menu is still in the access tree")
	}
	// The exit copy keeps painting through the 100ms transition.
	if r, _, _ := overlayPixel(tt, cx, cy); r < 200 {
		t.Fatalf("the menu vanished without an exit copy: %d", r)
	}
	tt.Advance(150 * time.Millisecond)
	tt.Frame()
	if r, g, b := overlayPixel(tt, cx, cy); r != 255 || g != 255 || b != 255 {
		t.Fatalf("the menu exit copy did not clear: %v %v %v", r, g, b)
	}
}

// TestSheetTransitionSlidesFromBottom protects the mobile sheet motion: the
// panel starts one full height below its rest and slides up over 200ms
// while its backdrop fades over 150ms.
func TestSheetTransitionSlidesFromBottom(t *testing.T) {
	open := false
	tt := ui.NewTesterWith(func(c *ui.Context) {
		if !open {
			return
		}
		ui.Overlay(c, func() {
			back := ui.Box(c.Key("sheet-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
				Background(ui.RGBA(0, 0, 0, 0.4)).Modal().Transition(clientui.SheetBackdropTransition())
			panel := ui.Box(c.Key("sheet-panel")).Children(func() {
				ui.ButtonBase(c.Key("sheet-button")).Label("Sheet button").Children(func() {
					ui.Text(c, "Sheet button")
				})
			}).
				Padding(16).Width(200).Height(100).Background(ui.RGB(255, 0, 0)).
				Transition(clientui.SheetTransition())
			panel.AttachTo(back, ui.AnchorBottom, ui.AnchorBottom)
		})
	}, 320, 320, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
	tt.Frame()
	bgR, _, _ := overlayPixel(tt, 4, 4)
	open = true
	tt.Frame()
	start, ok := tt.Access("Sheet button")
	if !ok {
		t.Fatalf("the sheet did not open: %q", tt.Texts())
	}
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	rest, ok := tt.Access("Sheet button")
	if !ok {
		t.Fatal("the sheet disappeared")
	}
	if start.Bounds.Y <= rest.Bounds.Y {
		t.Fatalf("the sheet did not slide from below: start %v rest %v", start.Bounds, rest.Bounds)
	}
	if r, _, _ := overlayPixel(tt, 4, 4); r >= bgR-8 {
		t.Fatalf("the sheet backdrop did not fade in: %d vs page %d", r, bgR)
	}
}

// TestModalPrunesBackgroundAndHoldsContentWidth protects two Modal contracts
// the Relay dialog defect violated: the backdrop must live directly in the
// window's overlay layer so MyGo prunes the page behind it from assistive
// technology (and from modal-leak audits), and a dialog's FillWidth content
// must sit inside the panel's 20-DIP side padding rather than past its card.
func TestModalPrunesBackgroundAndHoldsContentWidth(t *testing.T) {
	open := true
	bound := ""
	tt := ui.NewTesterWith(func(c *ui.Context) {
		ui.Button(c, "Outside").Label("Outside")
		ui.Text(c, "Behind text")
		if !open {
			return
		}
		panel, _ := clientui.Modal(c, "prune-probe", open, func() {
			ui.Text(c, "Relay hint").Wrap()
			ui.TextInput(c, &bound).Label("Relay URL").FillWidth()
		})
		panel.Width(480).Label("Dialog title")
	}, 1280, 820, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()

	if _, ok := tt.Access("Outside"); ok {
		t.Fatal("a background button stays in the accessibility tree while Modal is open")
	}
	if _, ok := tt.Access("Behind text"); ok {
		t.Fatal("background text stays in the accessibility tree while Modal is open")
	}
	dlg, ok := tt.AccessByRole(ui.RoleDialog, "Dialog title")
	if !ok {
		t.Fatalf("the dialog is missing from AccessAll: %+v", tt.AccessAll())
	}
	field, ok := tt.AccessByRole(ui.RoleTextField, "Relay URL")
	if !ok {
		t.Fatalf("the text field is missing from AccessAll: %+v", tt.AccessAll())
	}
	leftInset := field.Bounds.X - dlg.Bounds.X
	rightInset := (dlg.Bounds.X + dlg.Bounds.W) - (field.Bounds.X + field.Bounds.W)
	if leftInset < 19.5 || rightInset < 19.5 || field.Bounds.X+field.Bounds.W > dlg.Bounds.X+dlg.Bounds.W+0.5 {
		t.Fatalf("field bounds %v escape the dialog card %v (insets L=%.1f R=%.1f, want 20/20)",
			field.Bounds, dlg.Bounds, leftInset, rightInset)
	}

	open = false
	tt.Frame()
	if _, ok := tt.Access("Outside"); !ok {
		t.Fatal("the background button did not return to accessibility after close")
	}
}
