package clientui

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestSidebarThemeMatchesZCode(t *testing.T) {
	light := SidebarTheme(ui.LightTheme())
	if light.Background != ui.Hex("#f0f0f0") || light.Text != ui.Hex("#171717") ||
		light.Accent != ui.Hex("#000000") || light.Danger != ui.Hex("#e03131") {
		t.Errorf("the light sidebar drifted from Zai Light: %+v", light)
	}
	dark := SidebarTheme(ui.DarkTheme())
	if dark.Background != ui.Hex("#161616") || dark.Text != ui.Hex("#f5f5f5") ||
		dark.Accent != ui.Hex("#ffffff") || dark.Danger != ui.Hex("#ff5c5c") {
		t.Errorf("the dark sidebar drifted from Zai Dark: %+v", dark)
	}
	if sidebarMenuColor(true) != ui.Hex("#2b2b2b") || sidebarMenuColor(false) != ui.Hex("#ffffff") {
		t.Errorf("the menu surfaces drifted from ZCode")
	}
}

// TestInputSurfaceMatchesZaiTheme protects the composer's fill and focus
// state against the reference Zai theme: the input has its own token —
// white / #2b2b2b — that focus must not change; only the hairline steps from
// 10% to 15%.
func TestInputSurfaceMatchesZaiTheme(t *testing.T) {
	if got := InputSurface(LightTheme()); got != ui.Hex("#ffffff") {
		t.Errorf("light input surface = %v, want white", got)
	}
	if got := InputSurface(DarkTheme()); got != ui.Hex("#2b2b2b") {
		t.Errorf("dark input surface = %v, want Zai's #2b2b2b", got)
	}
	if got := InputBorderFocused(LightTheme()); got != ui.RGBA(0x0d, 0x0d, 0x0d, 0.15) {
		t.Errorf("light focused input border = %v, want 15%% black", got)
	}
	if got := InputBorderFocused(DarkTheme()); got != ui.RGBA(0xff, 0xff, 0xff, 0.15) {
		t.Errorf("dark focused input border = %v, want 15%% white", got)
	}
}

func TestBrandThemesMatchAcrossAppearances(t *testing.T) {
	if ThemeFor(false) != LightTheme() || ThemeFor(true) != DarkTheme() {
		t.Fatal("ThemeFor returned the wrong appearance")
	}
	// The app follows ZCode's neutral palette: black brand on the near-white
	// page, white brand on the near-black one.
	if LightTheme().Accent != ui.Hex("#000000") || DarkTheme().Accent != ui.Hex("#ffffff") {
		t.Fatal("the shared neutral accent drifted")
	}
	if LightTheme().Background != ui.Hex("#f8f8f8") || DarkTheme().Background != ui.Hex("#161616") {
		t.Fatal("the shared page palette drifted")
	}
}
