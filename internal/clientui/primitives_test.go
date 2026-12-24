package clientui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestTouchButtonTouchMetricsDisabledAndScale protects A11Y-03, STA-05, and
// PERM-02: touch buttons are at least 44 DIP tall at every text scale, grow
// rather than clip their label at 200% text, fire their Clicked handler only
// when enabled, and a disabled button keeps its label and disabled state.
func TestTouchButtonTouchMetricsDisabledAndScale(t *testing.T) {
	primaryClicks, disabledClicks := 0, 0
	tt := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(ThemeFor(c.Theme().Dark))
		ui.Column(c).FillWidth().Padding(Space16).Gap(Space8).Children(func() {
			if TouchButton(c, TouchButtonOptions{
				Key: "primary", Label: "New session", Primary: true,
			}).Clicked() {
				primaryClicks++
			}
			if TouchButton(c, TouchButtonOptions{
				Key: "disabled", Label: "Delete session", Destructive: true,
				Disabled: true, Tooltip: "Stop the session first",
			}).Clicked() {
				disabledClicks++
			}
		})
	}, 320, 300, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})

	tt.Frame()
	primary, ok := tt.AccessByRole(ui.RoleButton, "New session")
	if !ok || primary.Bounds.H < 44 || primary.Bounds.W < 44 {
		t.Fatalf("primary touch button = %+v (found %v), want at least 44x44", primary.Bounds, ok)
	}
	disabled, ok := tt.AccessByRole(ui.RoleButton, "Delete session")
	if !ok || !disabled.Disabled || disabled.Bounds.H < 44 {
		t.Fatalf("disabled touch button = %+v (found %v), want disabled and 44pt", disabled.Bounds, ok)
	}
	if err := tt.Click("New session"); err != nil {
		t.Fatalf("click primary: %v", err)
	}
	tt.Frame()
	if primaryClicks != 1 || disabledClicks != 0 {
		t.Fatalf("before disabled click: primary=%d disabled=%d, want 1 and 0", primaryClicks, disabledClicks)
	}
	// Aim directly at the disabled button's center: even a delivered pointer
	// press must not activate it.
	dcx, dcy := disabled.Bounds.X+disabled.Bounds.W/2, disabled.Bounds.Y+disabled.Bounds.H/2
	tt.ClickAt(dcx, dcy)
	tt.Frame()
	if disabledClicks != 0 || primaryClicks != 1 {
		t.Fatalf("disabled button dispatched: primary=%d disabled=%d", primaryClicks, disabledClicks)
	}

	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	primary2x, _ := tt.AccessByRole(ui.RoleButton, "New session")
	if primary2x.Bounds.H < 44 {
		t.Fatalf("200%% primary button height = %.1f, want >= 44", primary2x.Bounds.H)
	}
	labelR, ok := tt.Find("New session")
	if !ok {
		t.Fatalf("primary button label text missing")
	}
	if labelR.Y < primary2x.Bounds.Y-1 || labelR.Y+labelR.H > primary2x.Bounds.Y+primary2x.Bounds.H+1 {
		t.Fatalf("label %+v escapes button %+v at 200%% text", labelR, primary2x.Bounds)
	}
}

// TestTouchSearchFieldKeepsHeightAndClearsText protects the touch search
// field's geometry and state sync: the box stays 44 DIP tall before and after
// the clear button appears, the clear button is a 44×44 touch target with a
// readable label, and both the clear button and Escape clear the editor's
// own text as well as the bound query.
func TestTouchSearchFieldKeepsHeightAndClearsText(t *testing.T) {
	query := ""
	tt := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(ThemeFor(false))
		ui.Column(c).FillWidth().Padding(Space16).Children(func() {
			SearchField(c, SearchFieldOptions{
				Key: "filter", Query: &query, Label: "Filter sessions",
				Placeholder: "Search sessions", Density: DensityComfortable,
				ClearLabel: "Clear sessions",
			})
		})
	}, 320, 200, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
	tt.Frame()

	box, ok := tt.AccessByRole(ui.RoleSearch, "Filter sessions")
	if !ok || int(box.Bounds.H) != 44 {
		t.Fatalf("empty search box = %+v (found %v), want height 44", box.Bounds, ok)
	}
	if err := tt.Click("Filter sessions"); err != nil {
		t.Fatalf("focus search input: %v", err)
	}
	tt.Type("abc")
	tt.Frame()
	if query != "abc" {
		t.Fatalf("typed query = %q, want abc", query)
	}
	boxTyped, _ := tt.AccessByRole(ui.RoleSearch, "Filter sessions")
	if int(boxTyped.Bounds.H) != 44 {
		t.Fatalf("typed search box height = %.1f, want unchanged 44", boxTyped.Bounds.H)
	}
	clearBtn, ok := tt.AccessByRole(ui.RoleButton, "Clear sessions")
	if !ok || int(clearBtn.Bounds.W) != 44 || int(clearBtn.Bounds.H) != 44 {
		t.Fatalf("clear button = %+v (found %v), want 44x44", clearBtn.Bounds, ok)
	}
	if err := tt.Click("Clear sessions"); err != nil {
		t.Fatalf("click clear button: %v", err)
	}
	tt.Frame()
	if query != "" {
		t.Fatalf("query after clear button = %q, want empty", query)
	}
	input, ok := tt.AccessByRole(ui.RoleTextField, "Filter sessions")
	if !ok || input.Value != "" {
		t.Fatalf("input after clear button = %+v (found %v), want empty Value", input, ok)
	}

	// Type again and clear with Escape: both editor and binding must clear.
	if err := tt.Click("Filter sessions"); err != nil {
		t.Fatalf("refocus search input: %v", err)
	}
	tt.Type("xyz")
	tt.Frame()
	if query != "xyz" {
		t.Fatalf("second typed query = %q, want xyz", query)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if query != "" {
		t.Fatalf("query after Escape = %q, want empty", query)
	}
	input, _ = tt.AccessByRole(ui.RoleTextField, "Filter sessions")
	if input.Value != "" {
		t.Fatalf("input editor Value after Escape = %q, want empty", input.Value)
	}
	boxCleared, _ := tt.AccessByRole(ui.RoleSearch, "Filter sessions")
	if int(boxCleared.Bounds.H) != 44 {
		t.Fatalf("cleared search box height = %.1f, want 44", boxCleared.Bounds.H)
	}
}

// TestSessionRowTouchLongPressAndQuietIdle protects LIST-04 and §5.2: a touch
// long-press fires the row's long-press action without also opening the
// session, and an idle row shows no placeholder dot or running indicator.
func TestSessionRowTouchLongPressAndQuietIdle(t *testing.T) {
	longPresses, opens := 0, 0
	tt := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(ThemeFor(false))
		ui.Column(c).FillWidth().Padding(Space16).Children(func() {
			SessionRow(c, SessionRowOptions{
				Key: "idle", Title: "Quiet row", Status: "idle", RelativeTime: "3m",
				Density:     DensityComfortable,
				OnOpen:      func() { opens++ },
				OnLongPress: func() { longPresses++ },
			})
		})
	}, 320, 200, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
	tt.Frame()

	if _, ok := tt.AccessByRole(ui.RoleProgress, ""); ok {
		t.Fatalf("idle row rendered a progress indicator")
	}
	if _, ok := tt.Find("3m"); !ok {
		t.Fatalf("idle row lost its relative time: %q", tt.Texts())
	}
	if _, ok := tt.Find("3m · Idle"); ok {
		t.Fatalf("idle row appended redundant Idle text: %q", tt.Texts())
	}

	row, ok := tt.Access("Session Quiet row")
	if !ok {
		t.Fatalf("row main target missing")
	}
	if !strings.Contains(row.Description, "3m") {
		t.Fatalf("row AT description = %q, want relative time 3m read with the row", row.Description)
	}
	cx, cy := row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2
	tt.FingerDown(cx, cy)
	tt.Advance(600 * time.Millisecond)
	tt.Frame()
	tt.FingerUp(cx, cy)
	tt.Frame()
	if longPresses != 1 || opens != 0 {
		t.Fatalf("after long-press: long=%d open=%d, want long=1 open=0", longPresses, opens)
	}

	if err := tt.Click("Session Quiet row"); err != nil {
		t.Fatalf("tap row: %v", err)
	}
	tt.Frame()
	if opens != 1 || longPresses != 1 {
		t.Fatalf("after tap: open=%d long=%d, want open=1 long=1", opens, longPresses)
	}
}

// TestSessionRowBusyUsesReduceMotionRing protects MOT-03 and LIST-02 on touch
// rows: a busy touch row exposes the accessible running ring (which rests
// under ReduceMotion) and states pending count in metadata rather than a
// second trailing pill.
func TestSessionRowBusyUsesReduceMotionRing(t *testing.T) {
	tt := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(ThemeFor(false))
		SessionRow(c, SessionRowOptions{
			Key: "busy", Title: "Working row", Status: "busy", RelativeTime: "now", Pending: 2,
			Density: DensityComfortable,
		})
	}, 390, 120, ui.TesterOptions{
		Now:         time.Unix(1_700_000_000, 0),
		Preferences: ui.Preferences{ReduceMotion: true},
	})
	tt.Frame()
	// Awaiting approval replaces the relative time and carries the count only
	// past one ask (LIST-02: pending count in metadata, not a second pill).
	const wantMeta = "Running · Awaiting approval · 2"
	if _, ok := tt.Find(wantMeta); !ok {
		t.Fatalf("busy+pending row lost its combined metadata: %q", tt.Texts())
	}
	if tt.HasText("now") {
		t.Fatalf("the awaiting row still shows the relative time: %q", tt.Texts())
	}
	rowInfo, ok := tt.Access("Session Working row")
	if !ok || !strings.Contains(rowInfo.Description, wantMeta) {
		t.Fatalf("busy row AT description = %q, want it to include %q", rowInfo.Description, wantMeta)
	}
	// ReduceMotion holds the touch row's arc ring still (MOT-03).
	first := slices.Clone(tt.Image().Pix)
	tt.Advance(600 * time.Millisecond)
	tt.Frame()
	if !slices.Equal(first, tt.Image().Pix) {
		t.Error("busy touch row changed pixels under ReduceMotion, want the ring at rest")
	}
}
