package ui

import "github.com/egoist/mygo/ui"

// The app's own themes (ADR-0007: light and dark palettes are app-owned).
// Both start from MyGo's stock palettes and carry the Artemis accent, so the
// brand reads the same in either appearance.
func init() {
	light := ui.LightTheme()
	light.Accent = ui.RGB(0x6d, 0x28, 0xd9) // violet-700
	light.AccentHover = ui.RGB(0x7c, 0x3a, 0xed)
	light.AccentPressed = ui.RGB(0x5b, 0x21, 0xb6)
	light.AccentText = ui.RGB(0xff, 0xff, 0xff)
	appLight = light

	dark := ui.DarkTheme()
	dark.Accent = ui.RGB(0x8b, 0x5c, 0xf6) // violet-500
	dark.AccentHover = ui.RGB(0x9d, 0x74, 0xf9)
	dark.AccentPressed = ui.RGB(0x7c, 0x3a, 0xed)
	dark.AccentText = ui.RGB(0xff, 0xff, 0xff)
	appDark = dark
}

// appLight and appDark are the two themes.
var (
	appLight *ui.Theme
	appDark  *ui.Theme
)

// LightTheme returns the app's light theme.
func LightTheme() *ui.Theme { return appLight }

// DarkTheme returns the app's dark theme.
func DarkTheme() *ui.Theme { return appDark }

// ThemeFor returns the theme for an appearance: dark selects the dark
// theme, anything else the light one.
func ThemeFor(dark bool) *ui.Theme {
	if dark {
		return appDark
	}
	return appLight
}
