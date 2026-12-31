package clientui

import (
	"github.com/ijkzen/artemis/internal/clientui/icons"
	"strings"

	"github.com/egoist/mygo/ui"
)

// The settings pages' horizontal tile list: compact bordered tiles in a
// horizontally scrolling row, one per resource — a saved server, or a
// paired device. The reference settings have no such list; the tile keeps
// the card family's discipline (SHP-01/§2.3): a bordered input surface, no
// shadow, the hover fill as its one state step, and its actions in a menu
// (§5.2), never as stacked icons.

const (
	// SettingsTileWidth is a tile's fixed width; the row scrolls past it.
	SettingsTileWidth float32 = 216
	// SettingsTileRadius rounds a tile, one step under the card's 12
	// (§4.3 radii: 8–10 for list items).
	SettingsTileRadius float32 = 10
	// SettingsTileInsetX/Y pad a tile's content, and SettingsTileGap
	// separates adjacent tiles (A11Y-03: 8).
	SettingsTileInsetX float32 = Space12
	SettingsTileInsetY float32 = Space10
	SettingsTileGap    float32 = Space8
	// SettingsTileLineGap spaces a tile's meta lines, and
	// SettingsTileMoreSize is its overflow trigger's 24-DIP target.
	SettingsTileLineGap  float32 = Space4
	SettingsTileMoreSize float32 = Space24
)

// SettingsTileOptions adjusts one tile. Selected marks the tile the page
// currently shows; Muted dims one that no longer participates. StateDot,
// when set, draws the state mark before the title; Menu, when set with its
// label, draws the tile's overflow trigger and opens the menu.
type SettingsTileOptions struct {
	Selected bool
	Muted    bool
	StateDot func()
	Menu     func(m *ui.Menu)
	MenuKey  string
	MenuHint string
	// OnLongPress is the touch's row-action entry (LIST-04, LIST-05): the
	// tile's overflow menu stays for the pointer, and a held finger opens
	// the caller's action sheet where the embedded trigger cannot.
	OnLongPress func()
}

// SettingsTile builds one tile: the title line, then the muted meta lines
// the caller adds. It returns whether the tile itself was activated. The
// tile is a fixed-width column, so the row around it scrolls horizontally
// past the reading column.
func SettingsTile(c *ui.Context, key, title string, o SettingsTileOptions, meta func()) bool {
	t := c.Theme()
	tile := ui.ButtonBase(c.Key(key)).Width(SettingsTileWidth).Shrink(0).
		Radius(SettingsTileRadius).Padding(SettingsTileInsetY, SettingsTileInsetX).
		BorderWidth(1).BorderColor(t.Border).Background(InputSurface(t)).
		AlignItems(ui.Start).Justify(ui.Start).Label(title)
	if o.Selected {
		tile.Background(t.SurfaceHover)
	} else if tile.Hovered() {
		tile.Background(t.SurfaceHover)
	}
	if o.Muted {
		tile.Opacity(0.6)
	}
	tile.Children(func() {
		ui.Column(c).FillWidth().Gap(SettingsTileLineGap).Children(func() {
			ui.Row(c).FillWidth().Gap(Space8).AlignItems(ui.Center).Children(func() {
				if o.StateDot != nil {
					o.StateDot()
				}
				ui.Text(c, title).FontSize(SettingsIntroSize).Bold().Grow(1).Shrink(1).SingleLine()
				if o.Menu != nil {
					more := ui.ButtonBase(c.Key(key + "-" + o.MenuKey)).
						Width(SettingsTileMoreSize).Height(SettingsTileMoreSize).Radius(6).
						Center().Label(o.MenuHint)
					Tooltip(c, more, o.MenuHint)
					if more.Hovered() {
						more.Background(t.SurfaceHover)
					}
					more.Children(func() {
						ui.Icon(c, icons.Ellipsis).FontSize(16).TextColor(TextSubtle(t))
					})
					more.PopoverMenuButton(o.Menu, ui.PopoverMenuButtonOptions{Panel: func(panel ui.Element) {
						AnimateMenuPanel(panel)
					}})
				}
			})
			if meta != nil {
				meta()
			}
		})
	})
	if o.OnLongPress != nil && (tile.LongPressed() ||
		tile.Shortcut(ui.Shift, ui.KeyF10) || tile.Shortcut(0, ui.KeyContextMenu)) {
		o.OnLongPress()
	}
	return tile.Clicked()
}

// SettingsTileRow lays tiles in one horizontally scrolling line: the row
// keeps its content width, so tiles past the reading column scroll into
// view rather than wrap or squeeze. The row carries the card family's
// inset (px-4 py-3) on its content, so the resting tiles align with the
// card's rows while a scrolled row still runs to the card's edge, and it
// stretches its tiles to one height, so a two-line tile sits level with
// its three-line neighbours instead of floating mid-line (the row's
// default alignment centers).
func SettingsTileRow(c *ui.Context, build func()) ui.Element {
	scroll := ui.ScrollHorizontal(c).FillWidth()
	scroll.Children(func() {
		ui.Row(c).Gap(SettingsTileGap).Padding(SettingsRowInsetY, SettingsRowInsetX).
			AlignItems(ui.Stretch).Children(build)
	})
	return scroll
}

// SettingsTileMeta is one muted meta line inside a tile.
func SettingsTileMeta(c *ui.Context, text string) {
	ui.Text(c, text).FontSize(12).TextColor(c.Theme().TextMuted).SingleLine()
}

// DeviceTitle renders a device tile's first line: a manual rename wins, then
// the reported model, then a real hostname (never Android's bare "localhost"),
// then the stored server name (already the platform label on legacy auto rows),
// then the platform name. A caller replaces an empty result with the device ID.
func DeviceTitle(name string, nameCustom bool, model, hostname, os string) string {
	name = strings.TrimSpace(name)
	if nameCustom && name != "" {
		return name
	}
	if model = strings.TrimSpace(model); model != "" {
		return model
	}
	hostname = strings.TrimSpace(hostname)
	if hostname != "" && !strings.EqualFold(hostname, "localhost") {
		return hostname
	}
	if name != "" {
		return name
	}
	return deviceOSName(os)
}

// DeviceOSVersionLine renders a mobile device's system line: the friendly OS
// family name plus the reported OS version (for example `Android 17`), without
// a hostname suffix that would duplicate the title's name facts.
func DeviceOSVersionLine(os, osVersion string) string {
	name := deviceOSName(os)
	osVersion = strings.TrimSpace(osVersion)
	if osVersion == "" {
		return name
	}
	if name == "" {
		return osVersion
	}
	return name + " " + osVersion
}

func deviceOSName(os string) string {
	os = strings.TrimSpace(os)
	switch os {
	case "darwin":
		return "macOS"
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	case "android":
		return "Android"
	case "ios":
		return "iOS"
	}
	return os
}

// DevicePlatformLine renders the platform facts a device reported: the
// platform family as the platform names it, with its version, then the
// hostname. Desktop device tiles use it; a device that has reported nothing
// renders empty.
func DevicePlatformLine(os, osVersion, hostname string) string {
	os = deviceOSName(os)
	osVersion = strings.TrimSpace(osVersion)
	if osVersion != "" {
		if os == "" {
			os = osVersion
		} else {
			os += " " + osVersion
		}
	}
	// The bare "localhost" Android reports tells the reader nothing, so the
	// line drops it; a real hostname stays.
	hostname = strings.TrimSpace(hostname)
	if strings.EqualFold(hostname, "localhost") {
		hostname = ""
	}
	switch {
	case hostname == "":
		return os
	case os == "":
		return hostname
	default:
		return os + " · " + hostname
	}
}
