package clientui_test

import (
	"math"
	"strings"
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

// TestMobileActionSheetKeepsActionsVisibleWithLongTitle protects LIST-05,
// A11Y-06, and CPY-06: a long prompt-derived session title (wrapping to many
// lines before the two-line cap) plus a busy-delete reason must size the sheet
// to its measured header and keep Rename and Delete fully inside the window
// and clickable — never pushed below the bottom edge — at default and 200%
// text, and Cupertino's Cancel uses the active locale.
func TestMobileActionSheetKeepsActionsVisibleWithLongTitle(t *testing.T) {
	defer mobile.SetLook(mobile.Automatic)
	const longTitle = "当前设备硬件信息： | 项目 | 信息 || --- | --- || 机型 | MacBook Pro（`Mac16,8` / `Z1FE0007ZCH/A`） || 芯片 | Apple M4 Pro || CPU | 12 核（8 性能核 + 4 能效核） || GPU | M4 Pro 集成显卡，16 核，Metal 3 || 内存 | 48 GB 统一内存 || 存储 | 内部 SSD（Apple Fabric），460 GB 容量，可用约 173 GB || 内置屏 | Liquid Retina XDR"
	longMessage := "请先停止正在运行的会话，再删除。" + strings.Repeat("运行中的会话仍持有执行锁，删除会中断正在写入的文件。", 30)
	for _, look := range []struct {
		name string
		look mobile.Look
	}{{"cupertino", mobile.Cupertino}, {"material", mobile.Material}} {
		for _, tc := range []struct {
			name      string
			w, h      int
			scale     float32
			message   string
			wantAtCap bool
		}{
			{"default", 390, 844, 1, "请先停止正在运行的会话，再删除", false},
			{"small-200pct", 320, 568, 2, "请先停止正在运行的会话，再删除", false},
			{"capped-long-message", 320, 568, 1, longMessage, true},
		} {
			mobile.SetLook(look.look)
			open := true
			picked := ""
			tt := ui.NewTesterWith(func(c *ui.Context) {
				c.SetTheme(clientui.ThemeFor(false))
				ui.Box(c).Fill()
				clientui.MobileActionSheet(c, &open, clientui.MobileActionSheetOptions{
					Title: longTitle, Message: tc.message,
				},
					clientui.MobileAction{Label: "重命名会话", OnTap: func() { picked = "rename" }},
					clientui.MobileAction{Label: "删除会话", Destructive: true, OnTap: func() { picked = "delete" }},
				)
			}, tc.w, tc.h, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
			tt.SetLocale("zh-Hans")
			if tc.scale != 1 {
				tt.SetPreferences(ui.Preferences{TextScale: tc.scale, ReduceMotion: true})
			}
			tt.Frame()
			tt.Frame()
			tt.Advance(250 * time.Millisecond)
			tt.Frame()

			dialog, ok := tt.AccessByRole(ui.RoleDialog, longTitle)
			if !ok {
				t.Fatalf("%s/%s: dialog missing its full accessible title", look.name, tc.name)
			}
			capH := float32(tc.h) * 0.9
			if tc.wantAtCap {
				if dialog.Bounds.H > capH+1 || dialog.Bounds.H < capH-8 {
					t.Errorf("%s/%s: dialog height = %.1f, want the 0.9 window cap %.1f (±8)", look.name, tc.name, dialog.Bounds.H, capH)
				}
			} else if dialog.Bounds.H >= capH-1 {
				t.Errorf("%s/%s: dialog height = %.1f hit the cap, want a compact sheet with the title capped at two lines",
					look.name, tc.name, dialog.Bounds.H)
			}
			rename, okR := tt.AccessByRole(ui.RoleButton, "重命名会话")
			del, okD := tt.AccessByRole(ui.RoleButton, "删除会话")
			if !okR || !okD {
				t.Fatalf("%s/%s: sheet actions missing: rename=%v delete=%v", look.name, tc.name, okR, okD)
			}
			for _, a := range []ui.AccessInfo{rename, del} {
				if a.Bounds.H < 44 || a.Bounds.Y < dialog.Bounds.Y-0.5 ||
					a.Bounds.Y+a.Bounds.H > float32(tc.h)+0.5 ||
					a.Bounds.Y+a.Bounds.H > dialog.Bounds.Y+dialog.Bounds.H+0.5 {
					t.Errorf("%s/%s: action %q bounds %+v escape dialog %+v or window height %d",
						look.name, tc.name, a.Name, a.Bounds, dialog.Bounds, tc.h)
				}
			}
			if rename.Bounds.Y+rename.Bounds.H > del.Bounds.Y+0.5 {
				t.Errorf("%s/%s: rename %+v overlaps delete %+v", look.name, tc.name, rename.Bounds, del.Bounds)
			}
			if look.look == mobile.Cupertino {
				cancel, okC := tt.AccessByRole(ui.RoleButton, "取消")
				if !okC {
					t.Errorf("%s/%s: localized Cancel (取消) missing: %+v", look.name, tc.name, tt.AccessAll())
				} else if cancel.Bounds.Y+cancel.Bounds.H > float32(tc.h)+0.5 {
					t.Errorf("%s/%s: Cancel %+v escapes window height %d", look.name, tc.name, cancel.Bounds, tc.h)
				}
			}
			if err := tt.Click("删除会话"); err != nil {
				t.Fatalf("%s/%s: click Delete session: %v", look.name, tc.name, err)
			}
			tt.Frame()
			if picked != "delete" || open {
				t.Fatalf("%s/%s: picked=%q open=%v, want delete and closed", look.name, tc.name, picked, open)
			}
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

// TestMobileActionSheetHintExplainsDisabledChoice protects STA-05 on touch:
// an action carrying a Hint grows to fit its second line inside the measured
// sheet, and when disabled it neither fires OnTap nor closes the sheet.
func TestMobileActionSheetHintExplainsDisabledChoice(t *testing.T) {
	defer mobile.SetLook(mobile.Automatic)
	for _, look := range []mobile.Look{mobile.Cupertino, mobile.Material} {
		mobile.SetLook(look)
		open := true
		tapped := false
		tt := ui.NewTesterWith(func(c *ui.Context) {
			c.SetTheme(clientui.ThemeFor(false))
			ui.Box(c).Fill()
			clientui.MobileActionSheet(c, &open, clientui.MobileActionSheetOptions{Title: "Idle"},
				clientui.MobileAction{Label: "Rename", OnTap: func() { tapped = true }},
				clientui.MobileAction{
					Label: "Copy session directory", Hint: "This session has no directory to copy",
					Disabled: true, OnTap: func() { tapped = true },
				},
			)
		}, 390, 844, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
		tt.Frame()
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		tt.Frame()

		dialog, ok := tt.AccessByRole(ui.RoleDialog, "Idle")
		if !ok {
			t.Fatalf("%v: dialog missing", look)
		}
		disabled, ok := tt.AccessByRole(ui.RoleButton, "Copy session directory")
		if !ok || !disabled.Disabled {
			t.Fatalf("%v: disabled action = %+v (found %v)", look, disabled, ok)
		}
		if disabled.Bounds.H <= 52 {
			t.Errorf("%v: hinted row height = %.1f, want taller than the 52-DIP single-line row", look, disabled.Bounds.H)
		}
		if disabled.Bounds.Y+disabled.Bounds.H > dialog.Bounds.Y+dialog.Bounds.H+0.5 ||
			disabled.Bounds.Y+disabled.Bounds.H > 844 {
			t.Errorf("%v: hinted row %+v escapes dialog %+v or window", look, disabled.Bounds, dialog.Bounds)
		}
		tt.ClickAt(disabled.Bounds.X+disabled.Bounds.W/2, disabled.Bounds.Y+disabled.Bounds.H/2)
		tt.Frame()
		if tapped || !open {
			t.Fatalf("%v: disabled hinted action fired or closed the sheet: tapped=%v open=%v", look, tapped, open)
		}
	}
}
