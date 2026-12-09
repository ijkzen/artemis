package clientui

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

func TestSessionRowComfortableDensityAndActions(t *testing.T) {
	opened, action := 0, 0
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(SidebarTheme(ThemeFor(c.Theme().Dark)))
		SessionRow(c, SessionRowOptions{
			Key: "one", Title: "Ship the shared kit", Status: "busy", RelativeTime: "now",
			Pending: 1, Density: DensityComfortable, AlwaysShowActions: true,
			OnOpen: func() { opened++ },
			Actions: func() {
				if QuietIcon(c, "session-actions", "Session actions", "Session actions", icons.Ellipsis,
					QuietIconOptions{Density: DensityComfortable}).Clicked() {
					action++
				}
			},
		})
	}, 390, 160)
	tt.Frame()
	row, ok := tt.Access("Session Ship the shared kit")
	if !ok || int(row.Bounds.H) != 56 {
		t.Fatalf("comfortable row = %+v (found %v), want height 56", row.Bounds, ok)
	}
	button, ok := tt.Access("Session actions")
	if !ok || int(button.Bounds.W) != 44 || int(button.Bounds.H) != 44 {
		t.Fatalf("touch action = %+v (found %v), want 44x44", button.Bounds, ok)
	}
	for _, text := range []string{"Ship the shared kit", "now", "Running", "1 pending"} {
		if !tt.HasText(text) {
			t.Errorf("the row is missing %q: %q", text, tt.Texts())
		}
	}
	if err := tt.Click("Session actions"); err != nil {
		t.Fatalf("press the row action: %v", err)
	}
	if action != 1 || opened != 0 {
		t.Fatalf("action=%d open=%d, want only the action", action, opened)
	}
	if err := tt.Click("Session Ship the shared kit"); err != nil {
		t.Fatalf("open the session: %v", err)
	}
	if opened != 1 {
		t.Fatalf("open count = %d, want 1", opened)
	}
}

func TestSessionRowScalesWithoutShrinkingTouchTarget(t *testing.T) {
	tt := ui.NewTester(func(c *ui.Context) {
		SessionRow(c, SessionRowOptions{
			Key: "one", Title: "Large text", Status: "busy", RelativeTime: "now",
			Density: DensityComfortable, AlwaysShowActions: true,
			Actions: func() {
				QuietIcon(c, "session-actions", "Session actions", "Session actions", icons.Ellipsis,
					QuietIconOptions{Density: DensityComfortable})
			},
		})
	}, 320, 180)
	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	row, ok := tt.Access("Session Large text")
	if !ok || int(row.Bounds.H) != 64 {
		t.Fatalf("large-text row = %+v (found %v), want height 64", row.Bounds, ok)
	}
	action, ok := tt.Access("Session actions")
	if !ok || int(action.Bounds.W) != 44 || int(action.Bounds.H) != 44 {
		t.Fatalf("large-text action = %+v (found %v), want 44x44", action.Bounds, ok)
	}
}

func TestProjectRowToggle(t *testing.T) {
	toggles := 0
	tt := ui.NewTester(func(c *ui.Context) {
		ProjectRow(c, ProjectRowOptions{Key: "one", Name: "repo", OnToggle: func() { toggles++ }})
	}, 320, 100)
	tt.Frame()
	row, ok := tt.Access("Project repo")
	if !ok || int(row.Bounds.H) != 32 {
		t.Fatalf("compact project row = %+v (found %v), want height 32", row.Bounds, ok)
	}
	if err := tt.Click("Project repo"); err != nil {
		t.Fatalf("toggle the project: %v", err)
	}
	if toggles != 1 {
		t.Fatalf("toggle count = %d, want 1", toggles)
	}
}

// TestRunningRingTurns protects the running state's activity: the arc
// moves while the desktop allows motion and holds still when it asks for
// less.
func TestRunningRingTurns(t *testing.T) {
	t.Parallel()
	turned := func(reduced bool) bool {
		tt := ui.NewTesterWith(func(c *ui.Context) {
			runningRing(c, 16, "Running")
		}, 32, 32, ui.TesterOptions{
			Preferences: ui.Preferences{ReduceMotion: reduced},
			Now:         time.Unix(1_700_000_000, 0),
		})
		tt.Frame()
		first := slices.Clone(tt.Image().Pix)
		tt.Advance(600 * time.Millisecond)
		tt.Frame()
		return !slices.Equal(first, tt.Image().Pix)
	}
	if !turned(false) {
		t.Error("the ring drew the same pixels 600 ms later, want it turning")
	}
	if turned(true) {
		t.Error("the ring turned with ReduceMotion, want it at rest")
	}
}

// TestSessionRowRunningRing protects the desktop row's option: the busy
// row holds still under ReduceMotion, where the shared wheel spinner keeps
// turning.
func TestSessionRowRunningRing(t *testing.T) {
	t.Parallel()
	still := func(ring bool) bool {
		tt := ui.NewTesterWith(func(c *ui.Context) {
			SessionRow(c, SessionRowOptions{
				Key: "one", Title: "Run", Status: "busy", RunningRing: ring,
			})
		}, 320, 64, ui.TesterOptions{
			Preferences: ui.Preferences{ReduceMotion: true},
			Now:         time.Unix(1_700_000_000, 0),
		})
		tt.Frame()
		first := slices.Clone(tt.Image().Pix)
		tt.Advance(600 * time.Millisecond)
		tt.Frame()
		return slices.Equal(first, tt.Image().Pix)
	}
	if !still(true) {
		t.Error("the running ring turned with ReduceMotion, want it at rest")
	}
	if still(false) {
		t.Error("the default row held still with ReduceMotion, want the wheel spinner the ring replaces")
	}
}

// TestRunningRingIsAccessible protects the ring's name and unknown length
// for assistive technology.
func TestRunningRingIsAccessible(t *testing.T) {
	t.Parallel()
	tt := ui.NewTester(func(c *ui.Context) {
		runningRing(c, 16, "Running")
	}, 32, 32)
	tt.Frame()
	ring, ok := tt.AccessByRole(ui.RoleProgress, "Running")
	if !ok {
		t.Fatalf("the ring is not a progress indicator named Running: %+v", tt.AccessAll())
	}
	if ring.Min != 0 || ring.Max != 1 || ring.Now != -1 {
		t.Fatalf("ring range = %v..%v at %v, want unknown length 0..1", ring.Min, ring.Max, ring.Now)
	}
	if int(ring.Bounds.W) != 16 || int(ring.Bounds.H) != 16 {
		t.Fatalf("ring bounds = %+v, want 16x16", ring.Bounds)
	}
}
