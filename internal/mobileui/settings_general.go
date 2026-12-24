package mobileui

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The General page: appearance, language, and notifications, the desktop
// page's three controls in touch form.

// generalSettingsPage is the General category's page.
func (m *Mobile) generalSettingsPage(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("settings-general")).Fill().Background(t.Background).Children(func() {
		m.settingsPageBar(c, "general", nil)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.settingsIntro(c, "general")
				m.settingsJumpBlock(c, "general.appearance", m.appearanceRow)
				m.settingsJumpBlock(c, "general.language", m.languageRow)
				m.settingsJumpBlock(c, "general.notifications", m.notificationsRow)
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
		themeLabel := chosen
		for _, item := range themeItems {
			if item.Value == chosen {
				themeLabel = item.Label
			}
		}
		clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
			Key: "settings-appearance", Open: &m.appearanceSelectOpen,
			Value: chosen, Items: themeItems,
			TriggerLabel: msg(c, "settings.appearance.optionLabel", map[string]any{"value": themeLabel}),
			OnPick:       m.setAppearance,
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
		localeLabel := msg(c, "settings.language.system", nil)
		for _, item := range localeItems {
			if item.Value == chosen {
				localeLabel = item.Label
			}
		}
		clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
			Key: "settings-locale", Open: &m.localeSelectOpen,
			Value: chosen, Items: localeItems,
			TriggerLabel: msg(c, "settings.language.optionLabel", map[string]any{"value": localeLabel}),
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

// notificationsRow is the attention-notification switch: enabled by
// default, saved off-thread, and the General jump's notifications target.
func (m *Mobile) notificationsRow(c *ui.Context) {
	t := c.Theme()
	m.mu.Lock()
	enabled := m.prefs.Notifications
	m.mu.Unlock()
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Row(c).FillWidth().MinHeight(44).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).Gap(4).Children(func() {
				ui.Text(c, msg(c, "settings.notifications.enable", nil)).FontWeight(600).FontSize(16)
				ui.Text(c, msg(c, "settings.notifications.background", nil)).FontSize(13).
					TextColor(t.TextMuted).LineHeight(1.45)
			})
			on := enabled
			clientui.Switch(c.Key("settings-notifications"), &on).
				Label(msg(c, "settings.notifications.enable", nil))
			if on != enabled {
				m.setNotifications(on)
			}
		})
	})
}
