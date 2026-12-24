package clientui

import (
	"runtime"
	"time"

	"github.com/egoist/mygo/ui"
)

var (
	appLight *ui.Theme
	appDark  *ui.Theme
)

func init() {
	light := ui.LightTheme()
	applyZCodePalette(light)
	light.Focus = ui.RGBA(0x0d, 0x0d, 0x0d, 0.45)
	light.Selection = ui.RGBA(0x0d, 0x0d, 0x0d, 0.15)
	// The query map's hover card opens after the reference's 120ms rest
	// (HoverCard openDelay); MyGo derives the 80ms warm window from it.
	light.TooltipDelay = 120 * time.Millisecond
	if runtime.GOOS == "darwin" {
		light.Font = "SF Pro Text"
	}
	appLight = light

	dark := ui.DarkTheme()
	applyZCodePalette(dark)
	dark.Focus = ui.RGBA(0xff, 0xff, 0xff, 0.45)
	dark.Selection = ui.RGBA(0xff, 0xff, 0xff, 0.18)
	dark.TooltipDelay = 120 * time.Millisecond
	if runtime.GOOS == "darwin" {
		dark.Font = "SF Pro Text"
	}
	appDark = dark
}

// applyZCodePalette puts the ZCode neutral palette on t: a near-black page
// (#161616) or near-white one (#f8f8f8), 5% and 10% neutral layers, 10%
// hairlines, and the black/white brand. State colors stay semantic and only
// ever color real states.
func applyZCodePalette(t *ui.Theme) {
	if t.Dark {
		t.Background = ui.Hex("#161616")
		t.Surface = ui.RGBA(0xff, 0xff, 0xff, 0.05)
		t.SurfaceHover = ui.RGBA(0xff, 0xff, 0xff, 0.10)
		t.SurfacePressed = ui.RGBA(0xff, 0xff, 0xff, 0.14)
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
		t.Inverse = TooltipSurface(t)
		t.InverseText = TooltipForeground(t)
		return
	}
	t.Background = ui.Hex("#f8f8f8")
	t.Surface = ui.RGBA(0x0d, 0x0d, 0x0d, 0.03)
	t.SurfaceHover = ui.RGBA(0x0d, 0x0d, 0x0d, 0.05)
	t.SurfacePressed = ui.RGBA(0x0d, 0x0d, 0x0d, 0.10)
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
	// MyGo draws its intrinsic tooltips and toasts with Inverse; keep them on
	// ZCode's tooltip tokens.
	t.Inverse = TooltipSurface(t)
	t.InverseText = TooltipForeground(t)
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

// TextSubtle is the quietest text step, the reference's
// foreground-subtlest: trailing metadata such as a thought's duration or the
// streaming tail, one step dimmer than TextMuted.
func TextSubtle(t *ui.Theme) ui.Color {
	return t.TextMuted.Alpha(0.55)
}

// TextSubtlest is the reference theme's --color-foreground-subtlest: the
// foreground at 40% over the light page and the dark page's neutral-300 at
// 30%, one step dimmer than TextSubtle.
func TextSubtlest(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.RGBA(0xd4, 0xd4, 0xd4, 0.30)
	}
	return t.Text.Alpha(0.40)
}

// HoverFill is the reference's --color-hover, the hover fill of list rows on
// an opaque panel: 5% of the text color over either page. The theme's
// SurfaceHover is the 10% dark step the default dark theme uses, one step
// heavier than the Zai palette this client ships.
func HoverFill(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.RGBA(0xff, 0xff, 0xff, 0.05)
	}
	return t.SurfaceHover
}

// paneSelectedFill is the Zai palette's --color-selected: 5% neutral-900
// in light, 10% white in dark (styles.css:660,825). The theme's
// SurfacePressed is a heavier step than the tab strip's active fill.
func paneSelectedFill(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.RGBA(0xff, 0xff, 0xff, 0.10)
	}
	return ui.RGBA(0x0d, 0x0d, 0x0d, 0.05)
}

// menuHoverFill is the Zai palette's --color-menu-hover: #f0f0f0 in light,
// #363636 in dark (styles.css:723 and the .theme-zai-dark menu overrides).
func menuHoverFill(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.Hex("#363636")
	}
	return ui.Hex("#f0f0f0")
}

// paneActiveShadowColor is the side pane tab's active shadow tint:
// rgb(0 0 0 / 0.08) in SidePaneTabTrigger.tsx:160.
func paneActiveShadowColor() ui.Color {
	return ui.RGBA(0, 0, 0, 0.08)
}

// InputSurface is the composer editor's fill, the reference Zai theme's input
// token: white on the light page, #2b2b2b on the dark one. It is not a hover
// layer, and focus does not change it — only the hairline steps up.
func InputSurface(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.Hex("#2b2b2b")
	}
	return ui.Hex("#ffffff")
}

// InputSurfaceHover is InputSurface's hover step: a solid color, because a
// translucent hover layer would let the content behind a floating control
// show through it.
func InputSurfaceHover(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.Hex("#363636")
	}
	return ui.Hex("#ececec")
}

// InputBorderFocused is the focused editor's hairline, the reference theme's
// border-hover: 15% of the text color, one step above the idle 10% border.
func InputBorderFocused(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.RGBA(0xff, 0xff, 0xff, 0.15)
	}
	return ui.RGBA(0x0d, 0x0d, 0x0d, 0.15)
}

// InputBorderHover is the hovered editor's hairline, the reference's
// border-hover token: 15% of the text color. In the Zai theme the focused
// hairline is the same token, so hover and focus step the border up
// together.
func InputBorderHover(t *ui.Theme) ui.Color {
	return InputBorderFocused(t)
}

// SidebarTheme applies the neutral ZCode sidebar palette to a copy of base:
// the sidebar keeps the slightly darker light page ZCode gives it.
func SidebarTheme(base *ui.Theme) *ui.Theme {
	t := *base
	t.Radius = 8
	t.Spacing = 4
	if t.FontSize > 0 {
		t.FontSize = t.FontSize * 14 / 13
	}
	applyZCodePalette(&t)
	if !t.Dark {
		t.Background = ui.Hex("#f0f0f0")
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

// MenuPanel styles a menu panel drawn in the window: the window's surface, a
// hairline, the control radius, and the shadow of something floating.
func MenuPanel(t *ui.Theme, panel ui.Element) {
	panel.Background(InputSurface(t)).BorderWidth(1).BorderColor(t.Border).
		Radius(t.Radius).Shadow(0, 6, 20, 0, ui.RGBA(0, 0, 0, 0.18))
	AnimateMenuPanel(panel)
}

// SidebarMenuPanel gives a sidebar popover the shared menu surface: the
// menu color, one hairline border, and the menu radius.
func SidebarMenuPanel(t *ui.Theme, panel ui.Element) {
	panel.Background(sidebarMenuColor(t.Dark)).BorderWidth(1).BorderColor(t.Border).Radius(t.Radius)
	AnimateMenuPanel(panel)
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

// ComposerPanelSurface styles the composer's command panel: the menu
// surface, one hairline, the panel's radius, and the shadow the composer
// menus float with.
func ComposerPanelSurface(t *ui.Theme, panel ui.Element, radius float32) {
	shadow := ui.RGBA(0, 0, 0, 0.18)
	if t.Dark {
		shadow = ui.RGBA(0, 0, 0, 0.45)
	}
	panel.Background(sidebarMenuColor(t.Dark)).BorderWidth(1).BorderColor(t.Border).
		Radius(radius).Shadow(0, 16, 40, 0, shadow)
}

// QueueSheetSurface is the composer queue panel's sheet tone: the reference
// draws it on a translucent surface above the page, no shadow of its own.
func QueueSheetSurface(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.RGBA(255, 255, 255, 0.05)
	}
	return ui.RGBA(0, 0, 0, 0.03)
}

// ComposerMenuTheme is the theme a composer picker's menu draws its
// highlighted row with: the reference layout's menu hover, not the white
// brand the page's primary actions use. The chip stays in the page theme.
func ComposerMenuTheme(base *ui.Theme) *ui.Theme {
	t := *base
	if t.Dark {
		t.Accent = ui.Hex("#363636")
		t.AccentHover = ui.Hex("#3f3f3f")
		t.AccentPressed = ui.Hex("#474747")
	} else {
		t.Accent = ui.Hex("#ececec")
		t.AccentHover = ui.Hex("#e5e5e5")
		t.AccentPressed = ui.Hex("#dcdcdc")
	}
	t.AccentText = t.Text
	// The menus' hover layer is the reference's menu-hover token, not the
	// page's surface hover: a hard fill on the opaque menu surface.
	t.SurfaceHover = menuHoverColor(t.Dark)
	return &t
}

// menuHoverColor is the reference's --color-menu-hover: the hover and open
// fill of the menu rows on the opaque menu surface.
func menuHoverColor(dark bool) ui.Color {
	if dark {
		return ui.Hex("#363636")
	}
	return ui.Hex("#f0f0f0")
}

// MenuHoverFill is the reference's --color-menu-hover: the fill a drawn
// sidebar menu row takes while the pointer or the keys highlight it. The
// row's text keeps the foreground color over it.
func MenuHoverFill(t *ui.Theme) ui.Color { return menuHoverColor(t.Dark) }

// ComposerAgentMenuOptions is the agent picker's menu: the reference
// layout's mode menu rows carry a description under the title, so they are
// taller than the other pickers'.
func ComposerAgentMenuOptions(t *ui.Theme, end bool, width float32) ui.PopoverMenuButtonOptions {
	options := ComposerMenuOptions(t, end, width)
	options.Item = func(item ui.Element) {
		item.Padding(8).Radius(6).FontSize(13).MinHeight(52)
	}
	return options
}

// ComposerMenuOptions styles a composer picker's menu as the reference
// layout draws its dropdowns: the menu surface, one hairline, 8px corners,
// 4px padding, a soft shadow, and compact 28-high rows. The menu opens above
// the chip, because the composer sits at the page's bottom; end aligns it
// with the chip's end for controls near the row's end.
func ComposerMenuOptions(t *ui.Theme, end bool, width float32) ui.PopoverMenuButtonOptions {
	at, self := ui.AnchorTopStart, ui.AnchorBottomStart
	if end {
		at, self = ui.AnchorTopEnd, ui.AnchorBottomEnd
	}
	shadow := ui.RGBA(0, 0, 0, 0.18)
	if t.Dark {
		shadow = ui.RGBA(0, 0, 0, 0.45)
	}
	return ui.PopoverMenuButtonOptions{
		At:   at,
		Self: self,
		Panel: func(panel ui.Element) {
			panel.Background(sidebarMenuColor(t.Dark)).BorderWidth(1).BorderColor(t.Border).
				Radius(8).Padding(4).MinWidth(width).NoShadow().Shadow(0, 16, 40, 0, shadow)
			AnimateMenuAbovePanel(panel)
		},
		Item: func(item ui.Element) {
			item.Padding(4, 8).Radius(6).FontSize(13).MinHeight(30)
		},
	}
}

// SettingsBackdrop is the window wash the settings page paints behind its
// panel: the reference's background-alt, one step off the page either way
// (styles.css:283 light, :464 dark).
func SettingsBackdrop(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.Hex("#1e1e1e")
	}
	return ui.Hex("#f0f0f0")
}
