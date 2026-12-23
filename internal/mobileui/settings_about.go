package mobileui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/version"
)

// The About & Updates page: the versions this build carries, and the
// release channel the global config follows.

// aboutSettingsPage is the About category's page. The remote-only note
// closes it, the flat Settings tab's closing line.
func (m *Mobile) aboutSettingsPage(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("settings-about")).Fill().Background(t.Background).Children(func() {
		m.settingsPageBar(c, "about", nil)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.settingsIntro(c, "about")
				m.settingsJumpBlock(c, "about.version", m.versionsCard)
				m.settingsJumpBlock(c, "about.channel", m.channelCard)
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, "Artemis").FontWeight(600)
					ui.Text(c, msg(c, "mobile.settings.remoteOnly", nil)).
						TextColor(t.TextMuted).FontSize(12)
				})
			})
		})
	})
}

// versionsCard is the versions block: this build's version, then the
// attached server's and the protocol's.
func (m *Mobile) versionsCard(c *ui.Context) {
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		m.settingsValueRow(c, msg(c, "settings.about.versionLabel", nil), version.Version)
		if server, _, ok := m.activeServer(); ok {
			meta := server.Connection().Meta()
			m.settingsValueRow(c, msg(c, "settings.about.serverLabel", nil), meta.ServerVersion)
			m.settingsValueRow(c, msg(c, "settings.about.protocolLabel", nil), meta.ProtocolVersion)
		}
	})
}

// settingsValueRow is one read-only fact: the label at its leading edge and
// the value single-line at the trailing one.
func (m *Mobile) settingsValueRow(c *ui.Context, label, value string) {
	t := c.Theme()
	ui.Row(c).FillWidth().MinHeight(44).Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).FontSize(13).TextColor(t.TextMuted).Grow(1).Basis(0).SingleLine()
		ui.Text(c, value).FontSize(14).SingleLine().Shrink(1)
	})
}

// channelCard is the release channel the global config follows. The config
// read feeds it once per server, so the trigger shows the channel the
// server resolves today; a pick patches once, waiting out the write in
// flight.
func (m *Mobile) channelCard(c *ui.Context) {
	t := c.Theme()
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	tried := m.configTried[server.ID()]
	chosen := ""
	busy := m.configChannelBusy
	if m.configDoc != nil {
		chosen = m.configDoc.channel
	}
	note := m.configNote
	configErr := m.configErr
	m.mu.Unlock()
	if !tried {
		m.refreshConfig(server)
	}
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Text(c, msg(c, "settings.about.channel", nil)).FontWeight(600)
		ui.Text(c, msg(c, "settings.about.updates", nil)).TextColor(t.TextMuted).FontSize(13)
		channelItems := []clientui.SettingsSelectItem{
			{Value: "stable", Label: msg(c, "settings.config.channelStable", nil)},
			{Value: "beta", Label: msg(c, "settings.config.channelBeta", nil)},
		}
		clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
			Key: "about-channel", Open: &m.aboutChannelSelectOpen,
			Value: chosen, Items: channelItems,
			OnPick: func(choice string) {
				if server, _, ok := m.activeServer(); ok && !busy {
					m.applyChannel(server, choice)
				}
			},
		})
		if configErr != "" {
			ui.Text(c, configErr).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
		} else if note != "" {
			ui.Text(c, note).TextColor(t.TextMuted).FontSize(12)
		}
	})
}
