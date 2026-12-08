package mobileui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/version"
)

// The Settings tab. The full eleven-category settings parity is the sheets
// and settings ticket's scope; this tab carries the shell's own servers and
// the about line, and nothing an update check or a push would live in.

// settingsView builds the Settings tab's page.
func (m *Mobile) settingsView(c *ui.Context) {
	t := c.Theme()
	ui.Scroll(c).Fill().Children(func() {
		ui.Column(c.Key("settings-page")).FillWidth().Padding(12, 16).Gap(12).Children(func() {
			ui.Text(c, msg(c, "shell.rail.settings", nil)).Bold().FontSize(17)
			ui.Column(c).Gap(8).FillWidth().Children(func() {
				ui.Text(c, msg(c, "mobile.workspaces.servers", nil)).Bold()
				for _, serverID := range m.core.Servers() {
					serverID := serverID
					m.settingsServerRow(c, serverID)
				}
				if len(m.core.Servers()) == 0 {
					ui.Text(c, msg(c, "mobile.settings.none", nil)).TextColor(t.TextMuted)
				}
			})
			ui.Column(c).Gap(4).Children(func() {
				ui.Text(c, "Artemis").Bold()
				ui.Text(c, msg(c, "mobile.settings.version", map[string]any{"version": version.Version})).
					TextColor(t.TextMuted).FontSize(12)
				ui.Text(c, msg(c, "mobile.settings.remoteOnly", nil)).
					TextColor(t.TextMuted).FontSize(12)
			})
		})
	})
}

// settingsServerRow is one server's row with its state and its remove.
func (m *Mobile) settingsServerRow(c *ui.Context, serverID string) {
	t := c.Theme()
	server, err := m.core.Server(serverID)
	if err != nil {
		return
	}
	state := server.State()
	ui.Row(c.Key("settings-server-"+serverID)).Gap(8).AlignItems(ui.Center).Padding(8, 10).
		Background(t.Surface).Radius(8).
		Role(ui.RoleListItem).Label(msg(c, "shell.rail.server",
		map[string]any{"name": m.serverDisplayName(serverID)})).Children(func() {
		ui.Column(c).Gap(2).Children(func() {
			ui.Text(c, m.serverDisplayName(serverID)).Bold()
			ui.Text(c, string(state)).TextColor(t.TextMuted).FontSize(12)
		})
		ui.Spacer(c)
		ui.Box(c).Width(8).Height(8).Radius(4).Background(stateDotColor(t, state))
		if ui.Button(c, msg(c, "mobile.settings.remove", nil)).
			Label(msg(c, "mobile.settings.removeHint", nil)).Clicked() {
			m.RemoveServer(serverID)
		}
	})
}
