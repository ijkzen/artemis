package ui

import (
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/version"
)

// newSettingsWindow builds the singleton Settings window: the shell's
// settings categories with the managed server's live identity on the
// General page and the registry's servers with an add form on the Servers
// page. The remaining categories' full editors are the settings ticket's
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

// addServerForm is the Servers page's add form. Memory-only: nothing about
// it is ever persisted; the token reaches only the secret store, through
// AddServer.
type addServerForm struct {
	name     string
	endpoint string
	pin      string
	token    string
}

// complete reports whether the form has everything AddServer asks for.
func (f *addServerForm) complete() bool {
	return strings.TrimSpace(f.name) != "" &&
		strings.TrimSpace(f.endpoint) != "" &&
		strings.TrimSpace(f.pin) != "" &&
		strings.TrimSpace(f.token) != ""
}

// submitAddServer adds the form's server: the registry entry, the token in
// the secret store, the attach, and the rail's activation. A failure shows
// in the form; the fields stay.
//
// The worker never touches the form: its fields are bound to the text inputs
// by pointer and owned by the UI thread. It records the outcome under mu and
// asks for a repaint; serversSettings applies it on the next build.
func (d *Desktop) submitAddServer() {
	d.mu.Lock()
	form := d.addServer
	d.addServerDone = false
	d.addServerErr = ""
	d.mu.Unlock()
	spec := AddServerSpec{
		Name:     strings.TrimSpace(form.name),
		Endpoint: strings.TrimSpace(form.endpoint),
		Pin:      strings.TrimSpace(form.pin),
		Token:    strings.TrimSpace(form.token),
	}
	go func() {
		serverID, err := d.AddServer(spec)
		d.mu.Lock()
		if err != nil {
			d.addServerErr = err.Error()
		} else {
			d.addServerDone = true
		}
		d.mu.Unlock()
		if err != nil {
			// The attach that failed leaves the core silent, so ask for the
			// repaint that renders the notice; the success path's attach
			// bumped the revision already.
			d.onMain(func() {})
			return
		}
		d.onMain(func() { d.selectServer(serverID) })
	}()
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
			for i, category := range settingsCategories {
				i, category := i, category
				button := ui.Button(c, category).Justify(ui.Start)
				if d.settingsNav == i {
					button.Background(t.SurfacePressed)
				}
				if button.Clicked() {
					d.settingsNav = i
				}
			}
		})
		ui.Column(c).Grow(1).Padding(16, 20).Gap(8).Children(func() {
			switch d.settingsNav {
			case 0:
				d.generalSettings(c)
			case 2:
				d.serversSettings(c)
			default:
				ui.Text(c, settingsCategories[d.settingsNav]).Bold().Role(ui.RoleHeading).Level(2)
				ui.Text(c, "This category's editors are the settings ticket's scope.").
					TextColor(t.TextMuted)
			}
		})
	})
}

// generalSettings is the General page: the managed server's live identity.
func (d *Desktop) generalSettings(c *ui.Context) {
	t := c.Theme()
	ui.Text(c, "General").Bold().Role(ui.RoleHeading).Level(2)
	serverID, endpoint, state := d.managedSnapshot()
	ui.Text(c, "Managed server").TextColor(t.TextMuted).FontSize(12)
	ui.Text(c, "Identity: "+shortID(serverID))
	ui.Text(c, "Endpoint: "+endpoint)
	ui.Text(c, "Connection: "+string(state))
	ui.Text(c, "Version: "+version.Version).TextColor(t.TextMuted).FontSize(12)
}

// serversSettings is the Servers page: the registry's servers with their
// attached state, and the form that adds one. Pairing by QR or code, device
// management, and revocation are the settings ticket's scope; the pasted
// direct link is how the shell attaches to an existing server meanwhile.
func (d *Desktop) serversSettings(c *ui.Context) {
	t := c.Theme()
	// Apply a completed add before the fields are bound: a success clears the
	// form, a failure shows beside it. The worker recorded the outcome under
	// mu, so the form itself is only ever written here.
	d.mu.Lock()
	if d.addServerDone {
		d.addServer = addServerForm{}
		d.addServerDone = false
	}
	err := d.addServerErr
	d.mu.Unlock()
	ui.Text(c, "Servers").Bold().Role(ui.RoleHeading).Level(2)
	for _, entry := range d.registry.Servers() {
		state := "not attached"
		if server, err := d.core.Server(entry.ID); err == nil {
			state = string(server.State())
		}
		ui.Row(c.Key("server-" + entry.ID)).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, entry.Name).Grow(1)
			ui.Text(c, shortID(entry.Endpoint)).TextColor(t.TextMuted).FontSize(12)
			ui.Text(c, state).TextColor(t.TextMuted).FontSize(12)
		})
	}
	if len(d.registry.Servers()) == 0 {
		ui.Text(c, "No servers yet").TextColor(t.TextMuted)
	}
	ui.Text(c, "Add a server").Bold().Role(ui.RoleHeading).Level(3)
	ui.Text(c, "A direct link to an existing server: its endpoint, the certificate fingerprint it pairs with, and the device token it issued. Pairing by QR or code is the settings ticket's scope.").
		TextColor(t.TextMuted).FontSize(12)
	ui.TextInput(c.Key("add-name"), &d.addServer.name).Label("Name").Placeholder("Build box")
	ui.TextInput(c.Key("add-endpoint"), &d.addServer.endpoint).Label("Endpoint").Placeholder("https://artemis.example.com")
	ui.TextInput(c.Key("add-pin"), &d.addServer.pin).Label("Certificate fingerprint").Placeholder("sha256:…")
	ui.TextInput(c.Key("add-token"), &d.addServer.token).Label("Device token").Placeholder("dev_…")
	if ui.PrimaryButton(c.Key("add-server"), "Add server").Disabled(!d.addServer.complete()).Clicked() {
		d.submitAddServer()
	}
	if err != "" {
		ui.Text(c, err).TextColor(t.Danger)
	}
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
