package ui

import "github.com/egoist/mygo/ui"

func sidebarTheme(base *ui.Theme) *ui.Theme {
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

func sidebarContextMenuOptions(t *ui.Theme) ui.PopoverMenuOptions {
	return ui.PopoverMenuOptions{
		Panel: func(panel ui.Element) {
			panel.Background(sidebarMenuColor(t.Dark)).BorderWidth(1).BorderColor(t.Border).Radius(8)
		},
		Item: func(item ui.Element) {
			item.Padding(4, 8).Radius(6).FontSize(t.FontSize)
		},
	}
}

func sidebarMenuButtonOptions(t *ui.Theme, open *bool) ui.PopoverMenuButtonOptions {
	context := sidebarContextMenuOptions(t)
	return ui.PopoverMenuButtonOptions{
		At:    ui.AnchorBottomEnd,
		Self:  ui.AnchorTopEnd,
		Open:  open,
		Panel: context.Panel,
		Item:  context.Item,
	}
}
