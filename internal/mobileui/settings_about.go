package mobileui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/version"
)

// The About & Updates page: versions, Android update settings and state.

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
				m.settingsJumpBlock(c, "about.autoCheck", m.mobileAutoCheckRow)
				m.settingsJumpBlock(c, "about.updateStatus", m.mobileUpdateStatusBlock)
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
