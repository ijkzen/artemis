package ui

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// TestSidebarNewSessionTooltipUsesZCodeLook guards the shared hover hint on
// the sidebar's primary action: it must use the 448 max width and bordered
// Zai surface, not MyGo's intrinsic 320-wide shadowed tip.
func TestSidebarNewSessionTooltipUsesZCodeLook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		dark bool
		bg   uint8
	}{
		{"light", false, 0xf0},
		{"dark", true, 0x2b},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var d Desktop
			tt := ui.NewTesterWith(func(c *ui.Context) {
				c.SetTheme(clientui.ThemeFor(tc.dark))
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
			tip, ok := tt.AccessByRole(ui.RoleTooltip, "")
			if !ok {
				t.Fatalf("the New session row shows no tooltip; texts=%q", tt.Texts())
			}
			if math.Abs(float64(tip.Bounds.W-clientui.TooltipMaxWidth)) > 0.05 {
				t.Errorf("tooltip width = %v, want %v", tip.Bounds.W, clientui.TooltipMaxWidth)
			}
			// The ZCode hint sits 2 DIP from the row; MyGo's intrinsic one
			// sits 6.
			gap := row.Y - (tip.Bounds.Y + tip.Bounds.H)
			if gap < 0 {
				gap = tip.Bounds.Y - (row.Y + row.H)
			}
			if math.Abs(float64(gap-clientui.TooltipOffset)) > 0.05 {
				t.Errorf("tooltip gap = %v, want %v", gap, clientui.TooltipOffset)
			}
			img := tt.Image()
			midY := tip.Bounds.Y + tip.Bounds.H/2
			r, g, b, _ := img.At(int(tip.Bounds.X+4), int(midY)).RGBA()
			if uint8(r>>8) != tc.bg || uint8(g>>8) != tc.bg || uint8(b>>8) != tc.bg {
				t.Errorf("tooltip fill = (%d,%d,%d), want %#x", r>>8, g>>8, b>>8, tc.bg)
			}
			// The 1 DIP ZCode border darkens the edge; MyGo's intrinsic tip
			// has no border there.
			er, eg, eb, _ := img.At(int(tip.Bounds.X), int(midY)).RGBA()
			if uint8(er>>8) == tc.bg && uint8(eg>>8) == tc.bg && uint8(eb>>8) == tc.bg {
				t.Errorf("tooltip edge = (%d,%d,%d), want the 1 DIP ZCode border", er>>8, eg>>8, eb>>8)
			}
		})
	}
}
