package clientui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// TestPaneStripTouchOpenDoesNotAutoFocusSearch protects touch overview
// opening: on Android, focusing a text field on popover mount summons the
// soft keyboard and its focus transfer dismisses the PopoverBase. Touch
// opens with keyboard dismissed (user taps search to type); compact
// desktop keeps its auto-focus on open.
func TestPaneStripTouchOpenDoesNotAutoFocusSearch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		density   Density
		wantFocus bool
	}{
		{"touch density opens without auto focus", DensityComfortable, false},
		{"compact desktop opens with auto focus", DensityCompact, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			open, query, focus := false, "", false
			tt := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(LightTheme())
				PaneStrip(c, 400, []PaneTab{{Key: "a", Icon: icons.File, Title: "Alpha"}},
					0, PaneStripOptions{
						Density: tc.density,
						Overview: &PaneOverviewOptions{
							Open: &open, Query: &query, FocusQuery: &focus,
						},
					})
			}, 460, 160)
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			tt.Frame()
			if err := tt.Click("Search tabs"); err != nil {
				t.Fatalf("click overview trigger: %v", err)
			}
			tt.Frame()
			if !open {
				t.Fatalf("overview did not open")
			}
			if !open {
				t.Fatalf("overview did not open")
			}
			active, _ := tt.TextInputActive()
			if active != tc.wantFocus {
				t.Errorf("search input focused after open = %v, want %v", active, tc.wantFocus)
			}
		})
	}
}
