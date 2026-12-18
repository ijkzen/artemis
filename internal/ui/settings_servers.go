package ui

import (
	"context"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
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

// serversSettings is the Servers page's blocks: the registry's entries, the
// active server's pairing and devices, and the add form.
func (d *Desktop) serversSettings(c *ui.Context) {
	t := c.Theme()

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

	// The registry's entries, one list card with a remove on each row.
	entries := d.registry.Servers()
	if len(entries) == 0 {
		clientui.SettingsCard(c, func() {
			clientui.SettingsRow(c, msg(c, "settings.servers.none", nil), clientui.SettingsRowOptions{})
		})
	}
	if len(entries) > 0 {
		clientui.SettingsListCard(c, func() {
			for i, entry := range entries {
				entry := entry
				state := "—"
				if server, err := d.core.Server(entry.ID); err == nil {
					state = string(server.State())
				}
				clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
					ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
						ui.Column(c).Gap(2).Children(func() {
							ui.Text(c, entry.Name).FontSize(clientui.SettingsIntroSize)
							ui.Text(c, shortID(entry.Endpoint)).TextColor(t.TextMuted).FontSize(12)
						})
						ui.Spacer(c)
						ui.Text(c, state).TextColor(t.TextMuted).FontSize(12)
						if ui.Button(c, msg(c, "settings.servers.remove", nil)).Clicked() {
							d.RemoveServer(entry.ID)
						}
					})
				})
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

		clientui.SettingsCard(c, func() {
			clientui.SettingsRow(c, msg(c, "settings.servers.pair", nil), clientui.SettingsRowOptions{
				Description: msg(c, "settings.servers.pairHint", nil),
				Control: func() {
					if ui.Button(c, msg(c, "settings.servers.pairButton", nil)).Disabled(pairBusy).Clicked() {
						d.mintPairing(server)
					}
				},
				Detail: func() {
					if pairErr != "" {
						settingsError(c, pairErr)
						return
					}
					if link == "" {
						return
					}
					ui.Column(c).FillWidth().Gap(4).Children(func() {
						ui.Text(c, msg(c, "settings.servers.pairing", nil)).TextColor(t.TextMuted).FontSize(12)
						ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Text(c, link).FontSize(12).Grow(1).SingleLine()
							if ui.PrimaryButton(c, msg(c, "settings.servers.copy", nil)).Clicked() {
								copyPairLink(link)
								d.mu.Lock()
								d.pairErr = ""
								d.mu.Unlock()
							}
						})
					})
				},
			})
		})

		clientui.SettingsListCard(c, func() {
			clientui.SettingsListRow(c, clientui.SettingsListRowOptions{}, func() {
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, msg(c, "settings.servers.devices", nil)).FontSize(clientui.SettingsIntroSize).Grow(1)
					ui.Text(c, msg(c, "settings.devices.count", map[string]any{"count": len(devices)})).
						TextColor(t.TextMuted).FontSize(12)
				})
			})
			if devicesErr != "" {
				clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: true}, func() {
					settingsError(c, devicesErr)
				})
			}
			for _, device := range devices {
				device := device
				clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: true}, func() {
					ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						name := device.name
						if name == "" {
							name = string(device.id)
						}
						ui.Text(c, name).Grow(1).FontSize(clientui.SettingsIntroSize)
						if device.revoked != 0 {
							ui.Text(c, msg(c, "settings.devices.revokedShort", nil)).TextColor(t.TextMuted).FontSize(12)
						} else if ui.Button(c, msg(c, "settings.devices.revoke", nil)).Clicked() {
							d.revokeDevice(server, string(device.id))
						}
					})
				})
			}
			if len(devices) == 0 && devicesErr == "" {
				clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: true}, func() {
					ui.Text(c, msg(c, "settings.devices.none", nil)).TextColor(t.TextMuted).FontSize(12)
				})
			}
		})
		if !tried {
			d.refreshDevices(server)
		}
	}

	// The add form: a draft card with its own save, the only button the
	// page carries.
	clientui.SettingsCard(c, func() {
		clientui.SettingsRow(c, msg(c, "settings.servers.add", nil), clientui.SettingsRowOptions{
			Description: msg(c, "settings.servers.addHint", nil),
		})
		addRow := func(label string, key string, binding *string, placeholder string, top bool) {
			clientui.SettingsRow(c, label, clientui.SettingsRowOptions{
				TopDivider: top, ControlWidth: clientui.SettingsRowControlWide,
				Control: func() {
					ui.TextInput(c.Key(key), binding).Label(label).Placeholder(placeholder).FillWidth()
				},
			})
		}
		addRow(msg(c, "settings.servers.fieldName", nil), "add-name", &d.addServer.name,
			msg(c, "settings.servers.nameExample", nil), false)
		addRow(msg(c, "settings.servers.fieldEndpoint", nil), "add-endpoint", &d.addServer.endpoint,
			msg(c, "settings.servers.endpointExample", nil), true)
		addRow(msg(c, "settings.servers.fieldPin", nil), "add-pin", &d.addServer.pin,
			msg(c, "settings.servers.pinExample", nil), true)
		addRow(msg(c, "settings.servers.fieldToken", nil), "add-token", &d.addServer.token,
			msg(c, "settings.servers.tokenExample", nil), true)
		if err != "" {
			settingsError(c, err)
		}
		if ui.PrimaryButton(c, msg(c, "settings.servers.addServer", nil)).Disabled(!d.addServer.complete()).Clicked() {
			d.submitAddServer()
		}
	})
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
