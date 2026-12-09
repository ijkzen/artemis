package clientui

import (
	"runtime"

	"github.com/egoist/mygo/ui"
)

var (
	appLight *ui.Theme
	appDark  *ui.Theme
)

func init() {
	light := ui.LightTheme()
	light.Accent = ui.RGB(0x6d, 0x28, 0xd9)
	light.AccentHover = ui.RGB(0x7c, 0x3a, 0xed)
	light.AccentPressed = ui.RGB(0x5b, 0x21, 0xb6)
	light.AccentText = ui.RGB(0xff, 0xff, 0xff)
	if runtime.GOOS == "darwin" {
		light.Font = "SF Pro Text"
	}
	appLight = light

	dark := ui.DarkTheme()
	dark.Accent = ui.RGB(0x8b, 0x5c, 0xf6)
	dark.AccentHover = ui.RGB(0x9d, 0x74, 0xf9)
	dark.AccentPressed = ui.RGB(0x7c, 0x3a, 0xed)
	dark.AccentText = ui.RGB(0xff, 0xff, 0xff)
	if runtime.GOOS == "darwin" {
		dark.Font = "SF Pro Text"
	}
	appDark = dark
}

// LightTheme returns the shared Artemis light theme.
func LightTheme() *ui.Theme { return appLight }

// DarkTheme returns the shared Artemis dark theme.
func DarkTheme() *ui.Theme { return appDark }

// ThemeFor returns the shared theme for an appearance.
func ThemeFor(dark bool) *ui.Theme {
	if dark {
		return appDark
	}
	return appLight
}

// SidebarTheme applies the neutral ZCode sidebar palette to a copy of base.
func SidebarTheme(base *ui.Theme) *ui.Theme {
	t := *base
	t.Radius = 8
	t.Spacing = 4
	if t.FontSize > 0 {
		t.FontSize = t.FontSize * 14 / 13
	}
	if t.Dark {
		t.Background = ui.Hex("#161616")
		t.Surface = ui.RGBA(0xff, 0xff, 0xff, 0.05)
		t.SurfaceHover = ui.RGBA(0xff, 0xff, 0xff, 0.10)
		t.SurfacePressed = ui.RGBA(0xff, 0xff, 0xff, 0.10)
		t.Border = ui.RGBA(0xff, 0xff, 0xff, 0.10)
		t.Text = ui.Hex("#f5f5f5")
		t.TextMuted = ui.RGBA(0xd4, 0xd4, 0xd4, 0.60)
		t.Accent = ui.Hex("#ffffff")
		t.AccentHover = ui.Hex("#e5e5e5")
		t.AccentPressed = ui.Hex("#d4d4d4")
		t.AccentText = ui.Hex("#000000")
		t.Danger = ui.Hex("#ff5c5c")
		t.Warning = ui.Hex("#ff8a30")
		t.Success = ui.Hex("#46bf72")
	} else {
		t.Background = ui.Hex("#f0f0f0")
		t.Surface = ui.RGBA(0x0d, 0x0d, 0x0d, 0.03)
		t.SurfaceHover = ui.RGBA(0x0d, 0x0d, 0x0d, 0.05)
		t.SurfacePressed = ui.RGBA(0x0d, 0x0d, 0x0d, 0.05)
		t.Border = ui.RGBA(0x0d, 0x0d, 0x0d, 0.10)
		t.Text = ui.Hex("#171717")
		t.TextMuted = ui.RGBA(0x17, 0x17, 0x17, 0.70)
		t.Accent = ui.Hex("#000000")
		t.AccentHover = ui.Hex("#262626")
		t.AccentPressed = ui.Hex("#404040")
		t.AccentText = ui.Hex("#ffffff")
		t.Danger = ui.Hex("#e03131")
		t.Warning = ui.Hex("#e07b00")
		t.Success = ui.Hex("#1e8a3e")
	}
	t.InactiveAccent = t.Accent
	t.Focus = t.TextMuted
	t.Selection = t.SurfacePressed
	t.Inverse = t.Text
	t.InverseText = t.Background
	return &t
}

func sidebarMenuColor(dark bool) ui.Color {
	if dark {
		return ui.Hex("#2b2b2b")
	}
	return ui.Hex("#ffffff")
}

// SidebarMenuPanel gives a sidebar popover the shared menu surface: the
// menu color, one hairline border, and the menu radius.
func SidebarMenuPanel(t *ui.Theme, panel ui.Element) {
	panel.Background(sidebarMenuColor(t.Dark)).BorderWidth(1).BorderColor(t.Border).Radius(t.Radius)
}

// SidebarContextMenuOptions styles a desktop sidebar context menu.
func SidebarContextMenuOptions(t *ui.Theme) ui.PopoverMenuOptions {
	return ui.PopoverMenuOptions{
		Panel: func(panel ui.Element) {
			SidebarMenuPanel(t, panel)
		},
		Item: func(item ui.Element) {
			item.Padding(4, 8).Radius(6).FontSize(t.FontSize)
		},
	}
}

// SidebarMenuButtonOptions anchors and styles a desktop sidebar row menu.
func SidebarMenuButtonOptions(t *ui.Theme, open *bool) ui.PopoverMenuButtonOptions {
	context := SidebarContextMenuOptions(t)
	return ui.PopoverMenuButtonOptions{
		At:    ui.AnchorBottomEnd,
		Self:  ui.AnchorTopEnd,
		Open:  open,
		Panel: context.Panel,
		Item:  context.Item,
	}
}
