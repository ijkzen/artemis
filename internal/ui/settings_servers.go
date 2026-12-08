package ui

import (
	"context"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// The Servers page: the registry's entries with their attached state and
// their removal, the active server's paired devices with their revocation,
// and the pairing link that enrolls one more device.

// deviceRow is one paired device for the page.
type deviceRow struct {
	id      clientcore.ID
	name    string
	created int64
	revoked int64
}

// refreshDevices fetches the active server's paired devices once per
// server: the tried mark goes on before the fetch leaves, so a repaint
// during the fetch does not start a second one, and a failed fetch takes
// the mark back off.
func (d *Desktop) refreshDevices(server *clientcore.ServerCore) {
	serverID := server.ID()
	d.mu.Lock()
	if d.devicesTried == nil {
		d.devicesTried = map[string]bool{}
	}
	d.devicesTried[serverID] = true
	d.mu.Unlock()
	go func() {
		list, err := server.Connection().Devices(context.Background())
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if err != nil {
				d.devicesErr = err.Error()
				delete(d.devicesTried, serverID)
				return
			}
			d.devicesErr = ""
			if d.serverDevices == nil {
				d.serverDevices = map[string][]deviceRow{}
			}
			rows := make([]deviceRow, 0, len(list.Items))
			for _, device := range list.Items {
				rows = append(rows, deviceRow{
					id:      device.ID,
					name:    device.Name,
					created: device.CreatedAt,
					revoked: device.RevokedAt.Or(0),
				})
			}
			d.serverDevices[serverID] = rows
		})
	}()
}

// serversSettings is the Servers page.
func (d *Desktop) serversSettings(c *ui.Context) {
	t := c.Theme()
	settingsHeading(c, "settings.cat.servers")

	// Apply a completed add before the fields are bound: a success clears
	// the form, a failure shows beside it. The worker recorded the outcome
	// under mu, so the form itself is only ever written here.
	d.mu.Lock()
	if d.addServerDone {
		d.addServer = addServerForm{}
		d.addServerDone = false
	}
	err := d.addServerErr
	d.mu.Unlock()

	// The registry's entries.
	entries := d.registry.Servers()
	if len(entries) == 0 {
		ui.Text(c, msg(c, "settings.servers.none", nil)).TextColor(t.TextMuted)
	}
	for _, entry := range entries {
		entry := entry
		state := "—"
		if server, err := d.core.Server(entry.ID); err == nil {
			state = string(server.State())
		}
		ui.Row(c.Key("registry-" + entry.ID)).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, entry.Name).Grow(1)
			ui.Text(c, shortID(entry.Endpoint)).TextColor(t.TextMuted).FontSize(12)
			ui.Text(c, state).TextColor(t.TextMuted).FontSize(12)
			if ui.Button(c, msg(c, "settings.servers.remove", nil)).Clicked() {
				d.RemoveServer(entry.ID)
			}
		})
	}

	// The active server's pairing and devices. A server that is not
	// attached shows nothing to manage.
	if server, _, ok := d.activeServer(); ok {
		d.mu.Lock()
		link := d.pairLinks[server.ID()]
		pairBusy := d.pairBusy
		pairErr := d.pairErr
		devices := d.serverDevices[server.ID()]
		devicesErr := d.devicesErr
		tried := d.devicesTried[server.ID()]
		d.mu.Unlock()

		ui.Text(c, msg(c, "settings.servers.pair", nil)).Bold().Role(ui.RoleHeading).Level(3)
		settingsNote(c, "settings.servers.pairHint", nil)
		if pairErr != "" {
			settingsError(c, pairErr)
		}
		if link != "" {
			ui.Text(c, msg(c, "settings.servers.pairing", nil)).TextColor(t.TextMuted).FontSize(12)
			ui.Text(c, link).FontSize(12)
			if ui.PrimaryButton(c, msg(c, "settings.servers.copy", nil)).Clicked() {
				copyPairLink(link)
				d.mu.Lock()
				d.pairErr = ""
				d.mu.Unlock()
			}
		}
		if ui.Button(c, msg(c, "settings.servers.pairButton", nil)).Disabled(pairBusy).Clicked() {
			d.mintPairing(server)
		}

		ui.Text(c, msg(c, "settings.servers.devices", nil)).Bold().Role(ui.RoleHeading).Level(3)
		ui.Text(c, msg(c, "settings.devices.count", map[string]any{"count": len(devices)})).
			TextColor(t.TextMuted).FontSize(12)
		if devicesErr != "" {
			settingsError(c, devicesErr)
		}
		if len(devices) == 0 && devicesErr == "" {
			ui.Text(c, msg(c, "settings.devices.none", nil)).TextColor(t.TextMuted)
		}
		for _, device := range devices {
			device := device
			ui.Row(c.Key("device-" + string(device.id))).Gap(8).AlignItems(ui.Center).Children(func() {
				name := device.name
				if name == "" {
					name = string(device.id)
				}
				ui.Text(c, name).Grow(1)
				if device.revoked != 0 {
					ui.Text(c, msg(c, "settings.devices.revokedShort", nil)).TextColor(t.TextMuted).FontSize(12)
				} else if ui.Button(c, msg(c, "settings.devices.revoke", nil)).Clicked() {
					d.revokeDevice(server, string(device.id))
				}
			})
		}
		if !tried {
			d.refreshDevices(server)
		}
	}

	// The add form.
	ui.Text(c, msg(c, "settings.servers.add", nil)).Bold().Role(ui.RoleHeading).Level(3)
	settingsNote(c, "settings.servers.addHint", nil)
	if err != "" {
		settingsError(c, err)
	}
	form := &d.addServer
	ui.TextInput(c.Key("add-name"), &form.name).Label(msg(c, "settings.servers.fieldName", nil)).
		Placeholder(msg(c, "settings.servers.nameExample", nil))
	ui.TextInput(c.Key("add-endpoint"), &form.endpoint).Label(msg(c, "settings.servers.fieldEndpoint", nil)).
		Placeholder(msg(c, "settings.servers.endpointExample", nil))
	ui.TextInput(c.Key("add-pin"), &form.pin).Label(msg(c, "settings.servers.fieldPin", nil)).
		Placeholder(msg(c, "settings.servers.pinExample", nil))
	ui.TextInput(c.Key("add-token"), &form.token).Label(msg(c, "settings.servers.fieldToken", nil)).
		Placeholder(msg(c, "settings.servers.tokenExample", nil))
	if ui.PrimaryButton(c, msg(c, "settings.servers.addServer", nil)).Disabled(!d.addServer.complete()).Clicked() {
		d.submitAddServer()
	}
}

// mintPairing mints one pairing code and its artemis://pair link. It runs
// off the UI thread; the link lands under the shell's lock.
func (d *Desktop) mintPairing(server *clientcore.ServerCore) {
	serverID := server.ID()
	d.mu.Lock()
	d.pairBusy = true
	d.pairErr = ""
	d.mu.Unlock()
	go func() {
		grant, err := server.Connection().Pair(context.Background())
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.pairBusy = false
			if err != nil {
				d.pairErr = err.Error()
				return
			}
			if link := grant.PairLink.Or(""); link != "" {
				if d.pairLinks == nil {
					d.pairLinks = map[string]string{}
				}
				d.pairLinks[serverID] = link
			} else {
				d.pairErr = msgNow("settings.servers.noLink", nil)
			}
		})
	}()
}

// revokeDevice revokes one paired device. It runs off the UI thread; the
// devices refetch on the outcome.
func (d *Desktop) revokeDevice(server *clientcore.ServerCore, device string) {
	serverID := server.ID()
	go func() {
		err := server.Connection().RevokeDevice(context.Background(), device)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.devicesErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.devicesErr = ""
			delete(d.serverDevices, serverID)
			delete(d.devicesTried, serverID)
			d.mu.Unlock()
		})
	}()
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
