package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// TestSidebarNewSessionHasNoTooltip guards the sidebar's primary action
// against a hover hint: its label and shortcut already say what it does.
func TestSidebarNewSessionHasNoTooltip(t *testing.T) {
	t.Parallel()
	var d Desktop
	tt := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(false))
		ui.Column(c).Width(264).Children(func() {
			d.sidebarPrimary(c, true)
		})
	}, 480, 240, ui.TesterOptions{})
	tt.Frame()
	var row ui.Rect
	found := false
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleButton && strings.HasPrefix(a.Name, "New session") {
			row, found = a.Bounds, true
			break
		}
	}
	if !found {
		t.Fatalf("no New session button; texts=%q", tt.Texts())
	}
	tt.Move(row.X+row.W/2, row.Y+row.H/2)
	tt.Advance(120*time.Millisecond + clientui.TooltipEnterDuration + 50*time.Millisecond)
	tt.Frame()
	if tip, ok := tt.AccessByRole(ui.RoleTooltip, ""); ok {
		t.Fatalf("the New session button shows a tooltip %+v; texts=%q", tip.Bounds, tt.Texts())
	}
}
