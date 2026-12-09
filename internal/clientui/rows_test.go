package clientui

import (
	"testing"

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
