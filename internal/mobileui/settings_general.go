package mobileui

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The General page: the appearance and language picks, the desktop page's
// rows without its notifications switch — the touch shell posts none.

// generalSettingsPage is the General category's page.
func (m *Mobile) generalSettingsPage(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("settings-general")).Fill().Background(t.Background).Children(func() {
		m.settingsPageBar(c, "general", nil)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.settingsIntro(c, "general")
				m.appearanceRow(c)
				m.languageRow(c)
			})
		})
	})
}

// appearanceRow is the appearance pick: the trigger follows the system or
// pins one palette, and a change re-themes the shell on the pick's own
// repaint, the way the desktop's does.
func (m *Mobile) appearanceRow(c *ui.Context) {
	t := c.Theme()
	m.mu.Lock()
	chosen := m.prefs.Appearance
	m.mu.Unlock()
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Text(c, msg(c, "settings.appearance", nil)).FontWeight(600)
		ui.Text(c, msg(c, "settings.appearance.hint", nil)).TextColor(t.TextMuted).FontSize(13)
		themeItems := []clientui.SettingsSelectItem{
			{Value: appearanceSystem, Label: msg(c, "settings.appearance.system", nil), Icon: icons.Monitor},
			{Value: appearanceLight, Label: msg(c, "settings.appearance.light", nil), Icon: icons.Sun},
			{Value: appearanceDark, Label: msg(c, "settings.appearance.dark", nil), Icon: icons.Moon},
		}
		clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
			Key: "settings-appearance", Open: &m.appearanceSelectOpen,
			Value: chosen, Items: themeItems,
			OnPick: m.setAppearance,
		})
	})
}

// setAppearance records the appearance choice. The preference file's write
// runs off the calling thread: a view callback never waits on the file
// system.
func (m *Mobile) setAppearance(value string) {
	m.mu.Lock()
	m.prefs.Appearance = value
	prefs := m.prefs
	path := m.prefsPath
	m.mu.Unlock()
	go savePrefs(path, prefs)
}

// languageRow is the language pick: the app's locale, applied at once and
// rebuilt with the next frame.
func (m *Mobile) languageRow(c *ui.Context) {
	t := c.Theme()
	chosen := ""
	if m.win != nil {
		// ChosenLocale waits for the main thread when called off it; the
		// view runs on it once the app is up.
		chosen = mygo.App.ChosenLocale()
	}
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Text(c, msg(c, "settings.language", nil)).FontWeight(600)
		ui.Text(c, msg(c, "settings.language.restart", nil)).TextColor(t.TextMuted).FontSize(13)
		localeItems := []clientui.SettingsSelectItem{
			{Value: "", Label: msg(c, "settings.language.system", nil)},
			{Value: "en", Label: "English"},
			{Value: "zh-Hans", Label: "简体中文"},
		}
		clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
			Key: "settings-locale", Open: &m.localeSelectOpen,
			Value: chosen, Items: localeItems,
			OnPick: func(choice string) {
				if m.win != nil {
					// SetLocale waits for the main thread; the pick runs on it
					// once the app is up, as the desktop's does.
					mygo.App.SetLocale(choice)
				}
			},
		})
	})
}
