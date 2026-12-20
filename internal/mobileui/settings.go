package mobileui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
	"github.com/ijkzen/artemis/internal/version"
)

// The Settings tab: the saved servers and the active server's clients, as
// the same two cards the desktop's settings page shows, with the sheets
// behind them, and the about line.

// settingsView builds the Settings tab's page: the platform top bar over
// the single column of cards (SET-01's mobile form), with the about block
// at its end.
func (m *Mobile) settingsView(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("settings-page")).Fill().Background(t.Background).Children(func() {
		m.pageTitleBar(c, msg(c, "shell.rail.settings", nil), nil, nil)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.serversCard(c)
				m.clientsCard(c)
				m.mcpCard(c)
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, "Artemis").FontWeight(600)
					ui.Text(c, msg(c, "mobile.settings.version", map[string]any{"version": version.Version})).
						TextColor(t.TextMuted).FontSize(12)
					ui.Text(c, msg(c, "mobile.settings.remoteOnly", nil)).
						TextColor(t.TextMuted).FontSize(12)
				})
			})
		})
	})
	m.serversSheets(c)
	m.mcpSheets(c)
}

// serversCard is card one: the saved servers, a horizontal tile list with
// its add menu. A tile's menu renames or removes it.
func (m *Mobile) serversCard(c *ui.Context) {
	t := c.Theme()
	entries := m.registry.Servers()
	ui.Column(c).Gap(8).FillWidth().Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "settings.servers.hosts", nil)).Bold().Grow(1)
			m.settingsMenuButton(c, "servers-add", msg(c, "settings.servers.add", nil), func(menu *ui.Menu) {
				if menu.Item(msg(c, "settings.servers.addDirect", nil)).ID("servers-add-direct").Chosen() {
					m.addOpen = true
					m.addServerErr = ""
				}
				if menu.Item(msg(c, "settings.servers.addPaste", nil)).ID("servers-add-paste").Chosen() {
					m.pasteOpen = true
					m.pasteLink = ""
					m.pasteErr = ""
				}
			})
		})
		if len(entries) == 0 {
			ui.Text(c, msg(c, "settings.servers.none", nil)).TextColor(t.TextMuted)
			return
		}
		clientui.SettingsTileRow(c, func() {
			for _, entry := range entries {
				entry := entry
				state := clientkit.StateDisconnected
				if server, err := m.core.Server(entry.ID); err == nil {
					state = server.State()
				}
				m.mu.Lock()
				selected := m.activeServerID == entry.ID
				m.mu.Unlock()
				clicked := clientui.SettingsTile(c, "server-tile-"+entry.ID, entry.Name,
					clientui.SettingsTileOptions{
						Selected: selected,
						StateDot: func() { mobileServerStateDot(c, state) },
						Menu: func(menu *ui.Menu) {
							if menu.Item(msg(c, "common.rename", nil)).
								ID("server-rename-" + entry.ID).Chosen() {
								m.openRename(entry.Name, entry.ID, "")
							}
							menu.Separator()
							if menu.Item(msg(c, "common.delete", nil)).
								ID("server-remove-" + entry.ID).Danger().Chosen() {
								m.removeServerOpen = true
								m.removeServerID = entry.ID
							}
						},
						MenuKey:  "manage",
						MenuHint: msg(c, "settings.servers.manageNamed", map[string]any{"name": entry.Name}),
					}, func() {
						clientui.SettingsTileMeta(c, shortID(entry.Endpoint))
						clientui.SettingsTileMeta(c, mobileServerConnectionText(c, state))
					})
				if clicked {
					m.selectServer(entry.ID)
				}
			}
		})
	})
}

// clientsCard is card two: the active server's paired devices, each with
// the facts it reported, and the invite that enrolls one more.
func (m *Mobile) clientsCard(c *ui.Context) {
	t := c.Theme()
	server, serverID, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	devices := m.serverDevices[serverID]
	devicesErr := m.devicesErr
	tried := m.devicesTried[serverID]
	m.mu.Unlock()

	ui.Column(c).Gap(8).FillWidth().Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).Gap(4).Children(func() {
				ui.Text(c, msg(c, "settings.servers.clients", nil)).Bold()
				ui.Text(c, msg(c, "settings.servers.clientsHint", nil)).
					TextColor(t.TextMuted).FontSize(12)
			})
			m.settingsMenuButton(c, "devices-invite", msg(c, "settings.servers.invite", nil), func(menu *ui.Menu) {
				if menu.Item(msg(c, "settings.servers.inviteDirect", nil)).ID("invite-direct").Chosen() {
					m.mintPairing(server, "direct")
				}
				// The relay invite exists only while the server carries a
				// relay: its capability the /meta read advertises.
				if server.Connection().Has(clientcore.CapabilityRelay) {
					if menu.Item(msg(c, "settings.servers.inviteRelay", nil)).
						ID("invite-relay").Chosen() {
						m.mintPairing(server, "relay")
					}
				}
			})
			m.settingsMenuButton(c, "servers-more", msg(c, "settings.servers.more", nil), func(menu *ui.Menu) {
				if menu.Item(msg(c, "settings.servers.relayTitle", nil)).
					ID("servers-relay-url").Chosen() {
					m.relayOpen = true
					m.relayErr = ""
					m.relayNote = ""
					m.relayForm = mobileRelayForm{}
				}
			})
		})
		switch {
		case devicesErr != "":
			ui.Text(c, devicesErr).TextColor(t.Danger)
		case len(devices) == 0:
			ui.Text(c, msg(c, "settings.devices.none", nil)).TextColor(t.TextMuted)
		default:
			clientui.SettingsTileRow(c, func() {
				for _, device := range devices {
					device := device
					name := device.name
					if name == "" {
						name = string(device.id)
					}
					var menu func(menu *ui.Menu)
					if device.revoked == 0 {
						menu = func(menu *ui.Menu) {
							if menu.Item(msg(c, "common.rename", nil)).
								ID("device-rename-" + string(device.id)).Chosen() {
								m.openRename(device.name, serverID, string(device.id))
							}
							menu.Separator()
							if menu.Item(msg(c, "settings.devices.revoke", nil)).
								ID("device-revoke-" + string(device.id)).Danger().Chosen() {
								m.removeDeviceOpen = true
								m.removeDeviceID = string(device.id)
								m.removeDeviceName = name
							}
						}
					}
					clientui.SettingsTile(c, "device-tile-"+string(device.id), name,
						clientui.SettingsTileOptions{
							Muted:    device.revoked != 0,
							Menu:     menu,
							MenuKey:  "manage",
							MenuHint: msg(c, "settings.servers.manageNamed", map[string]any{"name": name}),
						}, func() {
							if platform := device.platformLine(); platform != "" {
								clientui.SettingsTileMeta(c, platform)
							}
							if line := m.deviceClientLine(c, device); line != "" {
								clientui.SettingsTileMeta(c, line)
							} else if device.revoked != 0 {
								clientui.SettingsTileMeta(c, msg(c, "settings.devices.revokedShort", nil))
							}
						})
				}
			})
		}
	})
	if !tried {
		m.refreshDevices(server)
	}
}

// deviceClientLine renders the client facts a device reported: the kind
// the page names, then the build.
func (m *Mobile) deviceClientLine(c *ui.Context, r serverDeviceRow) string {
	var kind string
	switch r.clientKind {
	case clientkit.KindDesktop:
		kind = msg(c, "settings.devices.kindDesktop", nil)
	case clientkit.KindMobile:
		kind = msg(c, "settings.devices.kindMobile", nil)
	case clientkit.KindSDK:
		kind = msg(c, "settings.devices.kindSdk", nil)
	}
	if kind == "" && r.appVersion == "" {
		return ""
	}
	line := kind
	if r.appVersion != "" {
		if line == "" {
			line = "artemis " + r.appVersion
		} else {
			line += " · artemis " + r.appVersion
		}
	}
	return line
}

// settingsMenuButton is a card header's menu trigger: a 44×44 ellipsis
// action with the shared input states, the touch shape of the desktop's
// icon button (SET-07's 28×28 trigger, grown to the touch target).
func (m *Mobile) settingsMenuButton(c *ui.Context, key, label string, build func(menu *ui.Menu)) {
	t := c.Theme()
	button := ui.ButtonBase(c.Key(key)).Width(44).Height(44).Radius(8).Center().Label(label)
	clientui.Tooltip(c, button, label)
	switch {
	case button.Pressed():
		button.Background(t.SurfacePressed)
	case button.Hovered():
		button.Background(t.SurfaceHover)
	}
	button.PopoverMenuButton(build, ui.PopoverMenuButtonOptions{Panel: func(panel ui.Element) {
		clientui.MenuPanel(c.Theme(), panel)
	}})
	button.Children(func() { ui.Icon(c, icons.Ellipsis).FontSize(20).TextColor(t.TextMuted) })
}

// serversSheets renders the Servers settings' sheets while they are open:
// the manual add, the paste-link draft, the invite, the rename, and the
// two removal confirmations.
func (m *Mobile) serversSheets(c *ui.Context) {
	m.addSheet(c)
	m.pasteSheet(c)
	m.inviteSheet(c)
	m.renameSheet(c)
	m.removeServerSheet(c)
	m.removeDeviceSheet(c)
	m.relaySheet(c)
}

// settingsSheet frames one sheet over the page, the workspace sheet's
// shape: the dimmed backdrop, the rounded card, and the rows inside.
func (m *Mobile) settingsSheet(c *ui.Context, open *bool, title string, build func()) {
	// The settings forms are the shared bottom sheets: a drag, a tap
	// outside or back closes them, and the drag raises them taller.
	clientui.MobileSheet(c, open, clientui.MobileSheetOptions{
		Detents: []float32{0.75, 0.95},
		Label:   title,
	}, func() {
		ui.Column(c).Padding(4, 16, 24, 16).Gap(8).FillWidth().Children(func() {
			ui.Text(c, title).FontSize(20).FontWeight(600)
			build()
		})
	})
}

// addSheet is the manual add, mirroring the desktop's dialog.
func (m *Mobile) addSheet(c *ui.Context) {
	t := c.Theme()
	// A completed add closes the sheet before the fields are bound.
	m.mu.Lock()
	if m.addServerDone {
		m.addServer = mobileAddServerForm{}
		m.addServerDone = false
		m.addOpen = false
	}
	err := m.addServerErr
	m.mu.Unlock()

	m.settingsSheet(c, &m.addOpen, msg(c, "settings.servers.add", nil), func() {
		ui.Text(c, msg(c, "settings.servers.addHint", nil)).
			TextColor(t.TextMuted).FontSize(12)
		addRow := func(key string, binding *string, label, placeholder string) {
			ui.TextInput(c.Key(key), binding).Label(label).Placeholder(placeholder).FillWidth()
		}
		addRow("add-name", &m.addServer.name,
			msg(c, "settings.servers.fieldName", nil), msg(c, "settings.servers.nameExample", nil))
		addRow("add-endpoint", &m.addServer.endpoint,
			msg(c, "settings.servers.fieldEndpoint", nil), msg(c, "settings.servers.endpointExample", nil))
		addRow("add-pin", &m.addServer.pin,
			msg(c, "settings.servers.fieldPin", nil), msg(c, "settings.servers.pinExample", nil))
		addRow("add-token", &m.addServer.token,
			msg(c, "settings.servers.fieldToken", nil), msg(c, "settings.servers.tokenExample", nil))
		if err != "" {
			ui.Text(c, err).TextColor(t.Danger).Role(ui.RoleAlert)
		}
		ui.Row(c).Gap(8).Children(func() {
			if ui.Button(c, msg(c, "settings.servers.addServer", nil)).
				Disabled(!m.addServer.complete()).Clicked() {
				m.submitAddServer()
			}
			if ui.Button(c, msg(c, "common.cancel", nil)).Height(44).Padding(0, 12).Clicked() {
				m.addOpen = false
				m.addServerErr = ""
			}
			ui.Spacer(c)
		})
	})
}

// pasteSheet adds a server from a minted artemis://pair link: the draft
// validates locally, the probe verifies the server's identity, and the
// claim stores the server. The stages render in the sheet, the way the
// desktop's confirmation window does.
func (m *Mobile) pasteSheet(c *ui.Context) {
	t := c.Theme()
	m.mu.Lock()
	stage := m.pasteStage
	probe := m.pasteProbe
	payload := m.pastePayload
	claimed := m.pasteClaimed
	pasteErr := m.pasteErr
	m.mu.Unlock()

	m.settingsSheet(c, &m.pasteOpen, msg(c, "settings.servers.pasteTitle", nil), func() {
		switch stage {
		case "probing":
			ui.Text(c, msg(c, "pair.probing", nil)).TextColor(t.TextMuted)
		case "claiming":
			ui.Text(c, msg(c, "pair.claiming", nil)).TextColor(t.TextMuted)
		case "ready":
			ui.Text(c, msg(c, "pair.identity", map[string]any{
				"server": probe.ServerVersion, "protocol": probe.ProtocolVersion,
			}))
			ui.Text(c, payload.Fingerprint).TextColor(t.TextMuted).FontSize(12).SingleLine()
		case "done":
			ui.Text(c, msg(c, "pair.done", map[string]any{"name": claimed}))
		default:
			ui.Text(c, msg(c, "settings.servers.pasteHint", nil)).
				TextColor(t.TextMuted).FontSize(12)
			ui.TextInput(c.Key("paste-link"), &m.pasteLink).
				Label(msg(c, "settings.servers.pasteTitle", nil)).
				Placeholder(msg(c, "settings.servers.pastePlaceholder", nil)).FillWidth()
		}
		if pasteErr != "" && stage != "done" {
			ui.Text(c, pasteErr).Role(ui.RoleAlert)
		}
		ui.Row(c).Gap(8).Children(func() {
			switch stage {
			case "probing", "claiming":
				// The workers own the sheet until they land.
			case "ready":
				if ui.Button(c, msg(c, "pair.confirm", nil)).Clicked() {
					m.claimPaste()
				}
				if ui.Button(c, msg(c, "common.cancel", nil)).Height(44).Padding(0, 12).Clicked() {
					m.resetPaste()
				}
			case "done":
				if ui.Button(c, msg(c, "common.close", nil)).Clicked() {
					m.resetPaste()
				}
			default:
				if ui.Button(c, msg(c, "settings.servers.pasteConnect", nil)).Clicked() {
					link := strings.TrimSpace(m.pasteLink)
					payload, err := clientkit.ParsePairLink(link)
					if err != nil {
						m.pasteErr = msg(c, "settings.servers.pasteInvalid", nil)
						return
					}
					m.pasteErr = ""
					m.probePaste(payload)
				}
				if ui.Button(c, msg(c, "common.cancel", nil)).Height(44).Padding(0, 12).Clicked() {
					m.resetPaste()
				}
			}
			ui.Spacer(c)
		})
	})
}

// resetPaste drops the paste sheet's join: nothing was claimed, nothing
// stored.
func (m *Mobile) resetPaste() {
	m.mu.Lock()
	m.pasteOpen = false
	m.pasteErr = ""
	m.pasteStage = ""
	m.pastePayload = clientkit.PairingPayload{}
	m.pasteProbe = clientkit.PairProbe{}
	m.pasteClaimed = ""
	m.mu.Unlock()
}

// inviteSheet shows the minted pairing: the link and the code beside it.
func (m *Mobile) inviteSheet(c *ui.Context) {
	m.settingsSheet(c, &m.inviteOpen, msg(c, "settings.servers.inviteTitle", nil), func() {
		server, serverID, ok := m.activeServer()
		if !ok {
			m.inviteOpen = false
			return
		}
		m.mu.Lock()
		link := m.pairLinks[serverID]
		code := m.pairCodes[serverID]
		busy := m.pairBusy
		pairErr := m.pairErr
		m.mu.Unlock()
		switch {
		case pairErr != "":
			ui.Text(c, pairErr).Role(ui.RoleAlert)
		case busy:
			ui.Text(c, msg(c, "settings.servers.pairing", nil))
		default:
			m.inviteRow(c, msg(c, "settings.servers.pairing", nil), link,
				msg(c, "settings.servers.copy", nil))
			m.inviteRow(c, msg(c, "settings.servers.inviteCode", nil), code,
				msg(c, "settings.servers.copyCode", nil))
		}
		if ui.Button(c, msg(c, "common.close", nil)).Clicked() {
			m.inviteOpen = false
		}
		_ = server
	})
}

// inviteRow is one value with its copy action.
func (m *Mobile) inviteRow(c *ui.Context, label, value, copy string) {
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Text(c, label).TextColor(t.TextMuted).FontSize(12)
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, value).FontSize(12).Grow(1).SingleLine()
			if ui.Button(c, copy).Height(44).Padding(0, 12).Clicked() {
				copyText(value)
			}
		})
	})
}

// renameSheet renames a server entry or a paired device.
func (m *Mobile) renameSheet(c *ui.Context) {
	m.mu.Lock()
	err := m.renameErr
	m.mu.Unlock()
	title := msg(c, "settings.servers.renameTitle", nil)
	m.mu.Lock()
	if m.renameDeviceID != "" {
		title = msg(c, "settings.devices.renameTitle", nil)
	}
	m.mu.Unlock()
	m.settingsSheet(c, &m.renameOpen, title, func() {
		ui.TextInput(c.Key("rename-value"), &m.renameValue).
			Label(msg(c, "settings.servers.fieldName", nil)).FillWidth()
		if err != "" {
			ui.Text(c, err).Role(ui.RoleAlert)
		}
		ui.Row(c).Gap(8).Children(func() {
			if ui.Button(c, msg(c, "common.save", nil)).
				Disabled(strings.TrimSpace(m.renameValue) == "").Clicked() {
				m.submitRename()
			}
			if ui.Button(c, msg(c, "common.cancel", nil)).Height(44).Padding(0, 12).Clicked() {
				m.renameOpen = false
				m.renameErr = ""
			}
			ui.Spacer(c)
		})
	})
}

// removeServerSheet confirms a server's removal, naming what it revokes.
func (m *Mobile) removeServerSheet(c *ui.Context) {
	if !m.removeServerOpen {
		return
	}
	m.mu.Lock()
	serverID := m.removeServerID
	m.mu.Unlock()
	name := m.serverDisplayName(serverID)
	t := c.Theme()
	ui.Overlay(c, func() {
		back := ui.Box(c.Key("servers-remove-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(ui.RGBA(0, 0, 0, 0.4)).Modal().Transition(clientui.BackdropTransition())
		card := ui.Column(c.Key("servers-remove-card")).MaxWidth(420).Padding(12, 16).Gap(8).
			Background(t.Background).Radius(10).Role(ui.RoleAlertDialog).
			Label(msg(c, "settings.servers.removeTitle", nil)).
			Transition(clientui.DialogTransition())
		card.Children(func() {
			ui.Text(c, msg(c, "settings.servers.removeTitle", nil)).Bold()
			ui.Text(c, msg(c, "settings.servers.removeBody", map[string]any{"name": name})).
				TextColor(t.TextMuted).FontSize(12)
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, msg(c, "common.cancel", nil)).Height(44).Padding(0, 12).Clicked() {
					m.removeServerOpen = false
				}
				if ui.Button(c, msg(c, "common.delete", nil)).TextColor(t.Danger).Height(44).Padding(0, 12).Clicked() {
					m.removeServerOpen = false
					m.RemoveServer(serverID)
				}
			})
		})
		card.AttachTo(back, ui.AnchorCenter, ui.AnchorCenter)
	})
}

// removeDeviceSheet confirms one device's revocation.
func (m *Mobile) removeDeviceSheet(c *ui.Context) {
	if !m.removeDeviceOpen {
		return
	}
	server, _, ok := m.activeServer()
	if !ok {
		m.removeDeviceOpen = false
		return
	}
	m.mu.Lock()
	deviceID := m.removeDeviceID
	name := m.removeDeviceName
	m.mu.Unlock()
	t := c.Theme()
	ui.Overlay(c, func() {
		back := ui.Box(c.Key("devices-remove-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(ui.RGBA(0, 0, 0, 0.4)).Modal().Transition(clientui.BackdropTransition())
		card := ui.Column(c.Key("devices-remove-card")).MaxWidth(420).Padding(12, 16).Gap(8).
			Background(t.Background).Radius(10).Role(ui.RoleAlertDialog).
			Label(msg(c, "settings.devices.removeTitle", nil)).
			Transition(clientui.DialogTransition())
		card.Children(func() {
			ui.Text(c, msg(c, "settings.devices.removeTitle", nil)).Bold()
			ui.Text(c, msg(c, "settings.devices.removeBody", map[string]any{"name": name})).
				TextColor(t.TextMuted).FontSize(12)
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, msg(c, "common.cancel", nil)).Height(44).Padding(0, 12).Clicked() {
					m.removeDeviceOpen = false
				}
				if ui.Button(c, msg(c, "settings.devices.revoke", nil)).TextColor(t.Danger).Clicked() {
					m.removeDeviceOpen = false
					m.revokeDevice(server, deviceID)
				}
			})
		})
		card.AttachTo(back, ui.AnchorCenter, ui.AnchorCenter)
	})
}
