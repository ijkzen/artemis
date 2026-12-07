package ui

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/version"
)

// newSettingsWindow builds the singleton Settings window: the shell's
// settings categories with the managed server's live identity on the
// General page. The categories' full editors are the settings ticket's
// scope.
func newSettingsWindow(d *Desktop) *mygo.Window {
	return mygo.NewWindow(mygo.WindowOptions{
		Title:   "Artemis Settings",
		Width:   720,
		Height:  480,
		Content: ui.View(d.settingsView),
	})
}

// settingsCategories is the settings window's category list.
var settingsCategories = []string{
	"General",
	"Notifications",
	"Servers",
	"Providers & Models",
	"Agents",
	"Commands",
	"Skills",
	"Permissions",
	"Config",
	"MCP",
	"About & Updates",
}

// settingsView builds the Settings window's content, with the app's theme
// like the main window's.
func (d *Desktop) settingsView(c *ui.Context) {
	c.SetTheme(ThemeFor(c.Theme().Dark).WithPreferences(c.Preferences()))
	t := c.Theme()
	ui.Row(c).Fill().Background(t.Background).Children(func() {
		ui.Column(c.Key("settings-nav")).Width(200).FillHeight().Padding(12, 12).Gap(4).
			BorderWidth(0, 1, 0, 0).BorderColor(t.Border).Children(func() {
			ui.Text(c, "Settings").Bold()
			for _, category := range settingsCategories {
				ui.Text(c, category).TextColor(t.TextMuted)
			}
		})
		ui.Column(c).Grow(1).Padding(16, 20).Gap(8).Children(func() {
			ui.Text(c, "General").Bold().Role(ui.RoleHeading).Level(2)
			serverID, endpoint, state := d.managedSnapshot()
			ui.Text(c, "Managed server").TextColor(t.TextMuted).FontSize(12)
			ui.Text(c, "Identity: "+shortID(serverID))
			ui.Text(c, "Endpoint: "+endpoint)
			ui.Text(c, "Connection: "+string(state))
			ui.Text(c, "Version: "+version.Version).TextColor(t.TextMuted).FontSize(12)
		})
	})
}

// managedSnapshot copies the managed child's identity for the settings
// page. The local token never appears here.
func (d *Desktop) managedSnapshot() (serverID, endpoint string, state clientkit.State) {
	if d.managed == nil {
		return "", "", clientkit.StateDisconnected
	}
	return d.managed.Fingerprint(), d.managed.Endpoint(), clientkit.State(d.managed.State())
}

// shortID shortens a long identity for display.
func shortID(id string) string {
	if id == "" {
		return "none"
	}
	if len(id) > 16 {
		return id[:16] + "…"
	}
	return id
}
