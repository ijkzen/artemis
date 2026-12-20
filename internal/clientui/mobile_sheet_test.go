package clientui_test

import (
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	"github.com/ijkzen/artemis/internal/clientui"
)

// TestMobileSheetAcceleratesThenDecelerates protects the bottom sheet's
// motion (DESIGN.md §4.5): the panel leaves the bottom edge from rest,
// accelerates into the middle of its 200ms cubic-bezier(.25,.1,.25,1) slide,
// decelerates monotonically into its detent without spring overshoot, and
// stops at 200ms.
func TestMobileSheetAcceleratesThenDecelerates(t *testing.T) {
	open := false
	tt := ui.NewTesterWith(func(c *ui.Context) {
		ui.Box(c).Fill().Background(ui.RGB(255, 255, 255))
		clientui.MobileSheet(c, &open, clientui.MobileSheetOptions{Detents: []float32{0.5}, Label: "Sheet"}, func() {
			ui.Box(c.Key("marker")).Size(40, 40).Label("Sheet marker")
		})
	}, 400, 800, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
	tt.Frame()
	open = true
	tt.Frame() // born below the window
	tt.Frame() // heads for the detent
	start, ok := tt.Access("Sheet marker")
	if !ok {
		t.Fatal("the sheet did not open")
	}
	// The sheet rests at winH - 0.5*winH = 400, below its 17-DIP grabber.
	restY := float32(417)
	steps := make([]float32, 0, 8)
	prev := start.Bounds.Y
	if prev < 790 {
		t.Fatalf("the sheet started at %v, want below the window", prev)
	}
	for range 8 {
		tt.Advance(25 * time.Millisecond)
		tt.Frame()
		marker, ok := tt.Access("Sheet marker")
		if !ok {
			t.Fatal("the sheet vanished mid-slide")
		}
		if marker.Bounds.Y < restY-0.1 {
			t.Fatalf("the sheet overshot its detent: y %v < %v", marker.Bounds.Y, restY)
		}
		steps = append(steps, prev-marker.Bounds.Y)
		prev = marker.Bounds.Y
	}
	if prev != restY {
		t.Fatalf("after 200ms the sheet is at %v, want its detent %v", prev, restY)
	}
	if steps[0] <= 0 || steps[1] <= steps[0]*1.2 {
		t.Fatalf("the sheet did not accelerate from rest: steps %v", steps)
	}
	for i := 2; i < len(steps); i++ {
		if steps[i] >= steps[i-1] {
			t.Fatalf("the sheet did not decelerate after accelerating: steps %v", steps)
		}
	}
	if steps[len(steps)-1] <= 0 || steps[len(steps)-1] > 4 {
		t.Fatalf("the last 25ms moved %v DIP, want a gentle arrival under 4 DIP", steps[len(steps)-1])
	}
	tt.Advance(400 * time.Millisecond)
	tt.Frame()
	if marker, _ := tt.Access("Sheet marker"); marker.Bounds.Y != restY {
		t.Fatalf("the sheet kept drifting after 200ms: y %v", marker.Bounds.Y)
	}
}

// TestMobileSheetDragDismissAndReduceMotion protects the sheet's dismissal
// paths under the curve animation: dragging it down and away closes it, a
// backdrop tap closes it, and ReduceMotion places it at its detent at once.
func TestMobileSheetDragDismissAndReduceMotion(t *testing.T) {
	open := true
	tt := ui.NewTesterWith(func(c *ui.Context) {
		ui.Box(c).Fill()
		clientui.MobileSheet(c, &open, clientui.MobileSheetOptions{Detents: []float32{0.5}, Label: "Sheet"}, func() {
			ui.Box(c.Key("marker")).Size(40, 40).Label("Sheet marker")
		})
	}, 400, 800, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
	tt.Frame()
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if marker, _ := tt.Access("Sheet marker"); marker.Bounds.Y != 417 {
		t.Fatalf("opened at %v, want 417 (400 + the 17-DIP grabber)", marker.Bounds.Y)
	}

	tt.FingerDown(200, 430)
	tt.Advance(16 * time.Millisecond)
	for y := float32(450); y <= 790; y += 40 {
		tt.FingerMove(200, y)
		tt.Frame()
		tt.Advance(16 * time.Millisecond)
	}
	tt.FingerUp(200, 790)
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if open {
		t.Fatal("dragging the sheet away left it open")
	}

	open = true
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	tt.Frame()
	if marker, _ := tt.Access("Sheet marker"); marker.Bounds.Y != 417 {
		t.Fatalf("ReduceMotion opened at %v, want 417 at once", marker.Bounds.Y)
	}
	tt.FingerDown(200, 100)
	tt.FingerUp(200, 100)
	tt.Frame()
	if open {
		t.Fatal("a tap outside left the sheet open")
	}
}

// TestMobileActionSheetRunsChoiceAndCloses protects the action sheet's
// choices and dismissal on both platform looks.
func TestMobileActionSheetRunsChoiceAndCloses(t *testing.T) {
	defer mobile.SetLook(mobile.Automatic)
	for _, look := range []struct {
		name string
		look mobile.Look
	}{{"cupertino", mobile.Cupertino}, {"material", mobile.Material}} {
		mobile.SetLook(look.look)
		open := true
		picked := ""
		tt := ui.NewTesterWith(func(c *ui.Context) {
			ui.Box(c).Fill()
			clientui.MobileActionSheet(c, &open, clientui.MobileActionSheetOptions{Title: "repo"},
				clientui.MobileAction{Label: "Manage", OnTap: func() { picked = "manage" }},
				clientui.MobileAction{Label: "Delete", Destructive: true, OnTap: func() { picked = "delete" }},
			)
		}, 390, 844, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
		tt.Frame()
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		tt.Frame()
		if err := tt.Click("Manage"); err != nil {
			t.Fatalf("%s: click Manage: %v", look.name, err)
		}
		tt.Frame()
		if picked != "manage" || open {
			t.Fatalf("%s: picked %q open %v, want manage and closed", look.name, picked, open)
		}
	}
}

// TestMobileSheetFitContentSizesAndGlides protects the content-sized sheet
// (DESIGN.md §2.3, MOT-01): the panel rests at its content's height rather
// than a fixed window fraction, glides to a new height over 200ms without
// overshoot when the content grows or shrinks, and caps at MaxDetent.
func TestMobileSheetFitContentSizesAndGlides(t *testing.T) {
	open := true
	bodyH := float32(120)
	tt := ui.NewTesterWith(func(c *ui.Context) {
		ui.Box(c).Fill()
		clientui.MobileSheet(c, &open, clientui.MobileSheetOptions{FitContent: true, MaxDetent: 0.9, Label: "Form"}, func() {
			ui.Column(c).FillWidth().Children(func() {
				ui.Box(c.Key("body")).Height(bodyH).FillWidth()
				ui.Button(c.Key("footer"), "Save").Height(44).FillWidth()
			})
		})
	}, 400, 800, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
	settle := func() {
		for range 12 {
			tt.Advance(20 * time.Millisecond)
			tt.Frame()
		}
	}
	tt.Frame()
	tt.Frame()
	settle()

	dialog, ok := tt.AccessByRole(ui.RoleDialog, "Form")
	if !ok {
		t.Fatal("the fit-content sheet did not open")
	}
	near := func(a, b float32) bool { return math.Abs(float64(a-b)) < 0.05 }
	// 120 body + 44 footer + 17 grabber = 181 DIP, resting on the bottom edge.
	if !near(dialog.Bounds.Y, 619) || !near(dialog.Bounds.H, 181) {
		t.Fatalf("initial dialog bounds = %+v, want Y 619 H 181", dialog.Bounds)
	}
	if footer, _ := tt.AccessByRole(ui.RoleButton, "Save"); !near(footer.Bounds.Y+footer.Bounds.H, 800) {
		t.Fatalf("footer bottom = %v, want the window bottom 800", footer.Bounds.Y+footer.Bounds.H)
	}

	// Growing glides the top edge up over 200ms, accelerating then decelerating
	// without overshoot.
	bodyH = 300
	tt.Frame() // measures the new content height
	tt.Frame() // starts the height glide
	prev := float32(619)
	steps := make([]float32, 0, 8)
	for range 8 {
		tt.Advance(25 * time.Millisecond)
		tt.Frame()
		dialog, _ = tt.AccessByRole(ui.RoleDialog, "Form")
		if dialog.Bounds.Y < 439-0.1 {
			t.Fatalf("growing sheet overshot its target: y %v < 439", dialog.Bounds.Y)
		}
		if dialog.Bounds.Y > prev+0.1 {
			t.Fatalf("growing sheet moved backward: y %v > %v", dialog.Bounds.Y, prev)
		}
		if footer, _ := tt.AccessByRole(ui.RoleButton, "Save"); !near(footer.Bounds.Y+footer.Bounds.H, 800) {
			t.Fatalf("growing sheet pushed its footer off the bottom: %+v", footer.Bounds)
		}
		steps = append(steps, prev-dialog.Bounds.Y)
		prev = dialog.Bounds.Y
	}
	if steps[0] <= 0 || steps[1] <= steps[0]*1.2 {
		t.Fatalf("the height glide did not accelerate from rest: steps %v", steps)
	}
	for i := 2; i < len(steps); i++ {
		if steps[i] >= steps[i-1] {
			t.Fatalf("the height glide did not decelerate after accelerating: steps %v", steps)
		}
	}
	if !near(dialog.Bounds.Y, 439) || !near(dialog.Bounds.H, 361) {
		t.Fatalf("grown dialog bounds = %+v, want Y 439 H 361", dialog.Bounds)
	}
	if footer, _ := tt.AccessByRole(ui.RoleButton, "Save"); !near(footer.Bounds.Y+footer.Bounds.H, 800) {
		t.Fatalf("grown footer bottom = %v, want 800", footer.Bounds.Y+footer.Bounds.H)
	}

	// Shrinking glides back down to the smaller height.
	bodyH = 120
	tt.Frame()
	tt.Frame()
	for range 10 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
	dialog, _ = tt.AccessByRole(ui.RoleDialog, "Form")
	if !near(dialog.Bounds.Y, 619) || !near(dialog.Bounds.H, 181) {
		t.Fatalf("shrunk dialog bounds = %+v, want Y 619 H 181", dialog.Bounds)
	}

	// Content taller than the cap rests at MaxDetent (720 DIP on 800).
	bodyH = 1200
	tt.Frame()
	tt.Frame()
	settle()
	dialog, _ = tt.AccessByRole(ui.RoleDialog, "Form")
	if !near(dialog.Bounds.Y, 80) || !near(dialog.Bounds.H, 720) {
		t.Fatalf("capped dialog bounds = %+v, want Y 80 H 720", dialog.Bounds)
	}
}
