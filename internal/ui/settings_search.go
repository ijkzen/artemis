// The desktop settings search binds the shell's dialog and two-second
// highlight jump to the shared clientui settings index.

package ui

import (
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

type settingsItem = clientui.SettingsSearchItem

const settingsJumpWindow = clientui.SettingsJumpWindow

func (d *Desktop) startJump(category, key string) {
	i := settingsPage(category)
	d.settingsNav = i
	d.refetchSettingsPage(i)
	d.settingsSearchOpen = false
	d.settingsSearchQuery = ""
	d.mu.Lock()
	d.settingsJumpKey = key
	d.settingsJumpAt = time.Now().Add(settingsJumpWindow)
	d.settingsJumpScrolled = key == "" || clientui.SettingsJumpSection(key)
	d.mu.Unlock()
	if key != "" {
		time.AfterFunc(settingsJumpWindow, func() { d.onMain(func() {}) })
	}
}

func (d *Desktop) jumpActive(key string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return key != "" && d.settingsJumpKey == key && time.Now().Before(d.settingsJumpAt)
}

func (d *Desktop) jumpScroll(el ui.Element, key string) {
	d.mu.Lock()
	first := d.settingsJumpKey == key && !d.settingsJumpScrolled && time.Now().Before(d.settingsJumpAt)
	if first {
		d.settingsJumpScrolled = true
	}
	d.mu.Unlock()
	if first {
		el.ScrollIntoView(ui.ScrollIntoViewOptions{Block: ui.ScrollCenter, Animation: &ui.Smooth})
	}
}

func (d *Desktop) settingsSearchMatches(c *ui.Context) []settingsItem {
	return clientui.MatchSettingsSearch(c, d.settingsSearchQuery)
}

func settingsItemRow(c *ui.Context, item settingsItem, chosen func()) {
	t := c.Theme()
	row := ui.ButtonBase(c.Key("settings-search-"+item.Key)).Height(clientui.SettingsNavItemHeight).
		FillWidth().Justify(ui.Start).AlignItems(ui.Center).Gap(clientui.SettingsNavItemGap).
		Radius(clientui.SettingsCardRadius).Padding(0, clientui.SettingsNavItemInsetX)
	row.Children(func() {
		ui.Icon(c, settingsIcon(item.Category)).FontSize(16).TextColor(t.Text)
		ui.Text(c, msg(c, item.LabelKey, nil)).Grow(1).SingleLine()
		ui.Text(c, msg(c, settingsCategoryKey(item.Category), nil)).
			FontSize(12).TextColor(t.TextMuted).SingleLine()
	})
	if row.Clicked() {
		chosen()
	}
}
