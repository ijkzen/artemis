package ui

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	qrcode "github.com/skip2/go-qrcode"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The Servers page: the saved servers this client reaches, as a horizontal
// tile list with its add menu, and the active server's paired devices as
// one more list with its invite menu. Every tile manages itself through
// its overflow menu; the removals confirm what they revoke.

// deviceRow is one paired device for the page: its identity, its state,
// and the facts it reported about itself.
type deviceRow struct {
	id         clientcore.ID
	name       string
	created    int64
	revoked    int64
	os         string
	osVersion  string
	arch       string
	hostname   string
	appVersion string
	clientKind string
}

// devicePlatformLine renders the platform facts a device reported, and
// deviceClientLine its client facts with the page's kind label. A device
// that has reported nothing leaves both empty.
func (r deviceRow) platformLine() string {
	return clientui.DevicePlatformLine(r.os, r.osVersion, r.hostname)
}

func (d *Desktop) deviceClientLine(r deviceRow) string {
	var kind string
	switch r.clientKind {
	case clientkit.KindDesktop:
		kind = msgNow("settings.devices.kindDesktop", nil)
	case clientkit.KindMobile:
		kind = msgNow("settings.devices.kindMobile", nil)
	case clientkit.KindSDK:
		kind = msgNow("settings.devices.kindSdk", nil)
	case "":
		kind = ""
	default:
		kind = r.clientKind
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

// refreshDevices fetches the active server's paired devices through a
// single-flight gate on server.DevicesStamp: it fetches on first build and
// whenever the devices.changed feed event (or a reconnect/restart) advances
// the stamp. Reads run silently in the background, so an open page swaps its
// rows in place without a loading flash, and never overlaps two fetches.
func (d *Desktop) refreshDevices(server *clientcore.ServerCore) {
	serverID := server.ID()
	stamp := server.DevicesStamp()
	d.mu.Lock()
	tok, start := clientcore.BeginFetchGate(&d.devicesTried, serverID, stamp)
	d.mu.Unlock()
	if !start {
		return
	}
	go func() {
		list, err := server.Connection().Devices(context.Background())
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if !clientcore.DoneFetchGate(&d.devicesTried, serverID, tok) {
				return
			}
			if err != nil {
				d.devicesErr = err.Error()
				return
			}
			d.devicesErr = ""
			if d.serverDevices == nil {
				d.serverDevices = map[string][]deviceRow{}
			}
			rows := make([]deviceRow, 0, len(list.Items))
			for _, device := range list.Items {
				metadata := clientcore.DeviceMetadataFromWire(device.Metadata)
				rows = append(rows, deviceRow{
					id:         device.ID,
					name:       device.Name,
					created:    device.CreatedAt,
					revoked:    device.RevokedAt.Or(0),
					os:         metadata.Os,
					osVersion:  metadata.OsVersion,
					arch:       metadata.Arch,
					hostname:   metadata.Hostname,
					appVersion: metadata.AppVersion,
					clientKind: metadata.ClientKind,
				})
			}
			d.serverDevices[serverID] = rows
		})
	}()
}

// serversSettings is the Servers page's two cards: the saved servers, and
// the active server's paired devices with their invite. The dialogs render
// from the settings page's root, through serversDialogs.
func (d *Desktop) serversSettings(c *ui.Context) {
	t := c.Theme()

	// Apply a completed add before the fields are bound: a success clears
	// the form and closes its modal, a failure shows beside it. The worker
	// recorded the outcome under mu, so the form itself is only ever
	// written here.
	d.mu.Lock()
	if d.addServerDone {
		d.addServer = addServerForm{}
		d.addServerDone = false
		d.addServerOpen = false
	}
	addOpen := d.addServerOpen
	addErr := d.addServerErr
	d.mu.Unlock()

	// Card one: the servers this client reaches, a horizontal tile list
	// with its add menu. A tile activates its server; its menu renames or
	// removes it. The managed child is one of them even though it never
	// enters the registry — it is this app's own server, attached with the
	// state directory's local token — so its fixed tile is synthesized
	// here: selectable, with no menu to rename or remove it.
	entries := d.registry.Servers()
	managedID := ""
	if d.managed != nil {
		managedID = d.managed.Fingerprint()
	}
	showManaged := managedID != ""
	for _, entry := range entries {
		if entry.ID == managedID {
			showManaged = false
			break
		}
	}
	clientui.SettingsCard(c, func() {
		hostsRow := ui.Row(c).FillWidth().Padding(clientui.SettingsRowInsetY, clientui.SettingsRowInsetX).
			Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "settings.servers.hosts", nil)).
				FontSize(clientui.SettingsIntroSize).Bold().Grow(1)
			d.iconMenuButton(c, "servers-add", msg(c, "settings.servers.add", nil), icons.Plus, func(m *ui.Menu) {
				if m.Item(msg(c, "settings.servers.addDirect", nil)).Icon(icons.MenuPencil()).
					ID("servers-add-direct").Chosen() {
					d.mu.Lock()
					d.addServerOpen = true
					d.mu.Unlock()
				}
				if m.Item(msg(c, "settings.servers.addPaste", nil)).Icon(icons.MenuExternalLink()).
					ID("servers-add-paste").Chosen() {
					d.mu.Lock()
					d.pastePairOpen = true
					d.pastePairLink = ""
					d.pastePairErr = ""
					d.mu.Unlock()
				}
			})
		})
		d.jumpScroll(hostsRow, "servers.add")
		if len(entries) == 0 && !showManaged {
			clientui.SettingsRow(c, msg(c, "settings.servers.none", nil), clientui.SettingsRowOptions{
				Description: msg(c, "settings.servers.addHint", nil),
			})
			return
		}
		clientui.SettingsTileRow(c, func() {
			if showManaged {
				d.managedTile(c, managedID)
			}
			for _, entry := range entries {
				entry := entry
				state := clientkit.StateDisconnected
				if server, err := d.core.Server(entry.ID); err == nil {
					state = server.State()
				}
				d.mu.Lock()
				selected := d.activeServerID == entry.ID
				d.mu.Unlock()
				clicked := clientui.SettingsTile(c, "server-tile-"+entry.ID, entry.Name,
					clientui.SettingsTileOptions{
						Selected: selected,
						StateDot: func() { serverStateDot(c, state) },
						Menu: func(m *ui.Menu) {
							if m.Item(msg(c, "common.rename", nil)).Icon(icons.MenuPencil()).
								ID("server-rename-" + entry.ID).Chosen() {
								d.openRename(entry.Name, entry.ID, "")
							}
							m.Separator()
							if m.Item(msg(c, "common.delete", nil)).Icon(icons.MenuTrash()).
								ID("server-remove-" + entry.ID).Danger().Chosen() {
								d.mu.Lock()
								d.removeServerOpen = true
								d.removeServerID = entry.ID
								d.mu.Unlock()
							}
						},
						MenuKey:  "manage",
						MenuHint: msg(c, "settings.servers.manageNamed", map[string]any{"name": entry.Name}),
					}, func() {
						clientui.SettingsTileMeta(c, shortID(entry.Endpoint))
						clientui.SettingsTileMeta(c, serverConnectionText(c, state))
					})
				if clicked {
					d.selectServer(entry.ID)
				}
			}
		})
	})

	// Card two: the active server's paired devices, each with the facts it
	// reported, and the invite that enrolls one more. A server that is not
	// attached shows nothing to manage.
	if server, _, ok := d.activeServer(); ok {
		d.mu.Lock()
		devices := d.serverDevices[server.ID()]
		devicesErr := d.devicesErr
		d.mu.Unlock()

		clientui.SettingsCard(c, func() {
			clientsRow := ui.Row(c).FillWidth().Padding(clientui.SettingsRowInsetY, clientui.SettingsRowInsetX).
				Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
				ui.Column(c).Grow(1).Gap(clientui.SettingsLabelToDescription).Children(func() {
					ui.Text(c, msg(c, "settings.servers.clients", nil)).
						FontSize(clientui.SettingsIntroSize).Bold()
					ui.Text(c, msg(c, "settings.servers.clientsHint", nil)).
						FontSize(12).TextColor(t.TextMuted)
				})
				d.iconMenuButton(c, "devices-invite", msg(c, "settings.servers.invite", nil), icons.Plus, func(m *ui.Menu) {
					if m.Item(msg(c, "settings.servers.inviteDirect", nil)).Icon(icons.MenuPlus()).
						ID("invite-direct").Chosen() {
						d.mintPairing(server, "direct")
					}
					// The relay invite exists only while the server carries
					// a relay: its capability the /meta read advertises.
					if server.Connection().Has(clientcore.CapabilityRelay) {
						if m.Item(msg(c, "settings.servers.inviteRelay", nil)).Icon(icons.MenuExternalLink()).
							ID("invite-relay").Chosen() {
							d.mintPairing(server, "relay")
						}
					}
				})
				d.iconMenuButton(c, "servers-more", msg(c, "settings.servers.more", nil), icons.Ellipsis, func(m *ui.Menu) {
					if m.Item(msg(c, "settings.servers.relayTitle", nil)).
						ID("servers-relay-url").Chosen() {
						d.openRelayDialog(server)
					}
				})
			})
			d.jumpScroll(clientsRow, "servers.devices")
			switch {
			case devicesErr != "":
				clientui.SettingsRow(c, devicesErr, clientui.SettingsRowOptions{})
			case len(devices) == 0:
				clientui.SettingsRow(c, msg(c, "settings.devices.none", nil), clientui.SettingsRowOptions{})
			default:
				clientui.SettingsTileRow(c, func() {
					for _, device := range devices {
						device := device
						name := device.name
						if name == "" {
							name = string(device.id)
						}
						platform := device.platformLine()
						client := d.deviceClientLine(device)
						var menu func(m *ui.Menu)
						if device.revoked == 0 {
							menu = func(m *ui.Menu) {
								if m.Item(msg(c, "common.rename", nil)).Icon(icons.MenuPencil()).
									ID("device-rename-" + string(device.id)).Chosen() {
									d.openRename(device.name, server.ID(), string(device.id))
								}
								m.Separator()
								if m.Item(msg(c, "settings.devices.revoke", nil)).Icon(icons.MenuTrash()).
									ID("device-revoke-" + string(device.id)).Danger().Chosen() {
									d.mu.Lock()
									d.removeDeviceOpen = true
									d.removeDeviceID = string(device.id)
									d.removeDeviceName = name
									d.mu.Unlock()
								}
							}
						} else {
							// A revoked device's token already stopped
							// working; its delete drops the row from the
							// list for good.
							menu = func(m *ui.Menu) {
								if m.Item(msg(c, "settings.devices.deleteTitle", nil)).Icon(icons.MenuTrash()).
									ID("device-delete-" + string(device.id)).Danger().Chosen() {
									d.mu.Lock()
									d.removeDeviceOpen = true
									d.removeDeviceRevoked = true
									d.removeDeviceID = string(device.id)
									d.removeDeviceName = name
									d.mu.Unlock()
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
								if platform != "" {
									clientui.SettingsTileMeta(c, platform)
								}
								if client != "" {
									clientui.SettingsTileMeta(c, client)
								} else if device.revoked != 0 {
									clientui.SettingsTileMeta(c, msg(c, "settings.devices.revokedShort", nil))
								}
							})
					}
				})
			}
		})
		// Fresh check runs inside the gate (no-op when fresh or in flight).
		d.refreshDevices(server)
	}

	// A failed add keeps its error until the modal reopens or succeeds.
	if addErr != "" && !addOpen {
		settingsError(c, addErr)
	}
}

// managedTile is the managed child's fixed tile in the servers list. The
// child never enters the registry — it is this app's own server, and its
// identity comes from the discovery handshake — so the tile carries no
// menu: there is no saved entry here to rename or remove.
func (d *Desktop) managedTile(c *ui.Context, serverID string) {
	state := clientkit.StateDisconnected
	if server, err := d.core.Server(serverID); err == nil {
		state = server.State()
	}
	d.mu.Lock()
	selected := d.activeServerID == serverID
	d.mu.Unlock()
	clicked := clientui.SettingsTile(c, "server-tile-"+serverID,
		msg(c, "settings.servers.managed", nil),
		clientui.SettingsTileOptions{
			Selected: selected,
			StateDot: func() { serverStateDot(c, state) },
		}, func() {
			clientui.SettingsTileMeta(c, serverConnectionText(c, state))
		})
	if clicked {
		d.selectServer(serverID)
	}
}

// iconMenuButton is a card header's 28-DIP icon trigger with its popover
// menu: the plus that adds, the invite that enrolls.
func (d *Desktop) iconMenuButton(c *ui.Context, key, label string, icon *ui.SVG, build func(m *ui.Menu)) {
	t := c.Theme()
	button := ui.ButtonBase(c.Key(key)).
		Width(clientui.IconControlSize).Height(clientui.IconControlSize).Radius(6).
		Center().Label(label)
	clientui.Tooltip(c, button, label)
	switch {
	case button.Pressed():
		button.Background(t.SurfacePressed)
	case button.Hovered():
		button.Background(t.SurfaceHover)
	}
	button.Children(func() { ui.Icon(c, icon).FontSize(16).TextColor(t.TextMuted) })
	button.PopoverMenuButton(build, ui.PopoverMenuButtonOptions{Panel: func(panel ui.Element) {
		clientui.MenuPanel(t, panel)
		panel.Padding(clientui.Space4)
	}})
}

// serversDialogs renders the Servers page's overlays while they are open:
// the add form, the paste-link draft, the invite, the rename, and the two
// removal confirmations. It runs at the settings page's root, beside the
// provider dialogs.
func (d *Desktop) serversDialogs(c *ui.Context) {
	d.addServerDialog(c)
	d.pastePairDialog(c)
	d.inviteDialog(c)
	d.renameDialog(c)
	d.removeServerDialog(c)
	d.removeDeviceDialog(c)
	d.relayDialog(c)
}

// settingsDialogFrame is one dialog's inner column, filling the panel's
// padded content box. The dialog's outer width belongs on panel.Width alone:
// repeating it here made a width-wide child sit inside the panel's 20-DIP
// side padding and paint past the card's right edge.
func settingsDialogFrame(c *ui.Context, build func()) {
	ui.Column(c).FillWidth().Gap(clientui.Space12).Children(build)
}

// addServerDialog is the manual add, moved out of the page's body: the
// four fields it always asked for, with its save.
func (d *Desktop) addServerDialog(c *ui.Context) {
	t := c.Theme()
	// A completed add closes the dialog before the fields are bound; the
	// worker recorded the outcome under mu.
	d.mu.Lock()
	if d.addServerDone {
		d.addServer = addServerForm{}
		d.addServerDone = false
		d.addServerOpen = false
	}
	open := d.addServerOpen
	err := d.addServerErr
	d.mu.Unlock()
	if !open {
		return
	}

	panel, dismissed := clientui.Modal(c, "servers-add", open, func() {
		settingsDialogFrame(c, func() {
			ui.Text(c, msg(c, "settings.servers.add", nil)).Bold().FontSize(clientui.SettingsTitleSize - 6)
			ui.Text(c, msg(c, "settings.servers.addHint", nil)).
				FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted).LineHeight(24.0 / 14.0)
			addRow := func(key string, binding *string, label, placeholder string) {
				ui.TextInput(c.Key(key), binding).Label(label).Placeholder(placeholder).FillWidth()
			}
			addRow("add-name", &d.addServer.name,
				msg(c, "settings.servers.fieldName", nil), msg(c, "settings.servers.nameExample", nil))
			addRow("add-endpoint", &d.addServer.endpoint,
				msg(c, "settings.servers.fieldEndpoint", nil), msg(c, "settings.servers.endpointExample", nil))
			addRow("add-pin", &d.addServer.pin,
				msg(c, "settings.servers.fieldPin", nil), msg(c, "settings.servers.pinExample", nil))
			addRow("add-token", &d.addServer.token,
				msg(c, "settings.servers.fieldToken", nil), msg(c, "settings.servers.tokenExample", nil))
			if err != "" {
				settingsError(c, err)
			}
			ui.Row(c).Gap(clientui.Space8).Children(func() {
				if ui.PrimaryButton(c, msg(c, "settings.servers.addServer", nil)).
					Disabled(!d.addServer.complete()).Clicked() {
					d.submitAddServer()
				}
				if ui.Button(c, msg(c, "common.cancel", nil)).Clicked() {
					d.mu.Lock()
					d.addServerOpen = false
					d.addServerErr = ""
					d.mu.Unlock()
				}
				ui.Spacer(c)
			})
		})
	})
	if dismissed {
		d.mu.Lock()
		d.addServerOpen = false
		d.addServerErr = ""
		d.mu.Unlock()
	}
	panel.Width(480).Label(msg(c, "settings.servers.add", nil))
}

// pastePairDialog adds a server from a minted artemis://pair link: the
// draft validates locally, then rides the confirmation screen the deep
// link opens.
func (d *Desktop) pastePairDialog(c *ui.Context) {
	d.mu.Lock()
	open := d.pastePairOpen
	d.mu.Unlock()
	if !open {
		return
	}
	t := c.Theme()
	panel, dismissed := clientui.Modal(c, "servers-paste", open, func() {
		settingsDialogFrame(c, func() {
			ui.Text(c, msg(c, "settings.servers.pasteTitle", nil)).Bold().FontSize(clientui.SettingsTitleSize - 6)
			ui.Text(c, msg(c, "settings.servers.pasteHint", nil)).
				FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted).LineHeight(24.0 / 14.0)
			ui.TextInput(c.Key("paste-link"), &d.pastePairLink).
				Label(msg(c, "settings.servers.pasteTitle", nil)).
				Placeholder(msg(c, "settings.servers.pastePlaceholder", nil)).FillWidth()
			if d.pastePairErr != "" {
				ui.Text(c, d.pastePairErr).TextColor(t.Danger).Role(ui.RoleAlert).
					FontSize(clientui.SettingsIntroSize)
			}
			ui.Row(c).Gap(clientui.Space8).Children(func() {
				if ui.PrimaryButton(c, msg(c, "settings.servers.pasteConnect", nil)).
					Clicked() {
					link := strings.TrimSpace(d.pastePairLink)
					if _, err := clientkit.ParsePairLink(link); err != nil {
						d.pastePairErr = msg(c, "settings.servers.pasteInvalid", nil)
						return
					}
					d.mu.Lock()
					d.pastePairOpen = false
					d.pastePairErr = ""
					d.mu.Unlock()
					// The confirmation screen owns the claim from here: it
					// probes the server and waits for the user's confirm.
					go d.handleDeepLink(link)
				}
				if ui.Button(c, msg(c, "common.cancel", nil)).Clicked() {
					d.mu.Lock()
					d.pastePairOpen = false
					d.pastePairErr = ""
					d.mu.Unlock()
				}
				ui.Spacer(c)
			})
		})
	})
	if dismissed {
		d.mu.Lock()
		d.pastePairOpen = false
		d.pastePairErr = ""
		d.mu.Unlock()
	}
	panel.Width(480).Label(msg(c, "settings.servers.pasteTitle", nil))
}

// Invite dialog metrics: outer dialog width on the 4-DIP grid, and a 240-DIP
// QR paper card holding a 224-DIP module canvas (8 DIP white margin around it).
const (
	inviteDialogWidth float32 = 440
	inviteQRSize      float32 = 240
	inviteQRCanvas    float32 = 224
)

// inviteCopyFeedback is how long a copied icon button shows its check mark.
const inviteCopyFeedback = 2 * time.Second

// inviteDialog shows the minted pairing as a QR of its artemis://pair link on
// top and two read-only inputs (pairing link, pairing code), each with its own
// copy icon button on the right. There is deliberately no close button: the
// modal closes on a backdrop click or Escape (dismissed).
func (d *Desktop) inviteDialog(c *ui.Context) {
	t := c.Theme()
	server, _, ok := d.activeServer()
	serverID := ""
	if ok {
		serverID = server.ID()
	}
	d.mu.Lock()
	open := d.inviteOpen
	link := d.pairLinks[serverID]
	code := d.pairCodes[serverID]
	busy := d.pairBusy
	pairErr := d.pairErr
	copyErr := d.inviteCopyErr
	d.mu.Unlock()
	if !open {
		return
	}

	var matrix [][]bool
	qrErr := ""
	if !busy && pairErr == "" {
		if strings.TrimSpace(link) == "" {
			pairErr = msgNow("settings.servers.noLink", nil)
		} else {
			matrix, qrErr = d.inviteQRMatrix(link)
		}
	}

	panel, dismissed := clientui.Modal(c, "servers-invite", open, func() {
		settingsDialogFrame(c, func() {
			ui.Text(c, msg(c, "settings.servers.inviteTitle", nil)).Bold().FontSize(clientui.SettingsTitleSize - 6)
			ui.Text(c, msg(c, "settings.servers.inviteQrHint", nil)).
				FontSize(13).TextColor(t.TextMuted).LineHeight(1.5)
			switch {
			case busy:
				inviteBusySkeleton(c)
			case pairErr != "" || qrErr != "":
				text := pairErr
				if text == "" {
					text = qrErr
				}
				settingsError(c, text)
				ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
					if ok && ui.Button(c, msg(c, "settings.servers.inviteRetry", nil)).Clicked() {
						d.mintPairing(server, d.inviteKind())
					}
				})
			default:
				ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
					inviteQRCard(c, matrix, msg(c, "settings.servers.inviteQrAlt", nil))
				})
				d.inviteCopyField(c, "invite-link", "link", msg(c, "settings.servers.pairing", nil),
					link, msg(c, "settings.servers.copy", nil))
				d.inviteCopyField(c, "invite-code", "code", msg(c, "settings.servers.inviteCode", nil),
					code, msg(c, "settings.servers.copyCode", nil))
				if copyErr != "" {
					settingsError(c, msg(c, "sidebar.copyFailed", map[string]any{"error": copyErr}))
				}
			}
		})
	})
	if dismissed {
		d.closeInviteDialog()
	}
	panel.Width(inviteDialogWidth).Label(msg(c, "settings.servers.inviteTitle", nil))
}

// inviteQRCard draws the minted pair link as black modules on a white
// quiet-zone field inside a fixed paper card in both light and dark themes.
// Horizontal runs of dark modules merge into physical-pixel-aligned rects so
// edges never blur or seam.
//
// designlint:allow raw-color: 二维码黑白码点固定配色以保证深浅主题下摄像头可识别
func inviteQRCard(c *ui.Context, matrix [][]bool, alt string) {
	t := c.Theme()
	paper := ui.RGB(255, 255, 255)
	ink := ui.RGB(0, 0, 0)
	ui.Box(c.Key("invite-qr")).Width(inviteQRSize).Height(inviteQRSize).
		Padding(clientui.Space8).Radius(8).Border(clientui.Hairline, t.Border).
		Background(paper).Children(func() {
		box := ui.Box(c.Key("invite-qr-matrix")).Width(inviteQRCanvas).Height(inviteQRCanvas).
			Role(ui.RoleImage).Label(alt)
		box.Draw(func(p *ui.Painter, r ui.Rect) {
			p.Fill(r, paper, 0)
			n := len(matrix)
			if n == 0 {
				return
			}
			scale := p.Scale()
			if scale <= 0 {
				scale = 1
			}
			snap := func(v float32) float32 {
				return float32(math.Round(float64(v*scale))) / scale
			}
			xEdges := make([]float32, n+1)
			yEdges := make([]float32, n+1)
			for i := 0; i <= n; i++ {
				xEdges[i] = snap(r.X + r.W*float32(i)/float32(n))
				yEdges[i] = snap(r.Y + r.H*float32(i)/float32(n))
			}
			for y := 0; y < n; y++ {
				row := matrix[y]
				limit := min(n, len(row))
				for x := 0; x < limit; x++ {
					if !row[x] {
						continue
					}
					start := x
					for x+1 < limit && row[x+1] {
						x++
					}
					p.Fill(ui.Rect{
						X: xEdges[start], Y: yEdges[y],
						W: xEdges[x+1] - xEdges[start], H: yEdges[y+1] - yEdges[y],
					}, ink, 0)
				}
			}
		})
	})
}

// inviteBusySkeleton mirrors the ready body footprint (QR card box plus two
// labelled 32-DIP field boxes) so minting never shifts the panel height.
func inviteBusySkeleton(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
		ui.Box(c).Width(inviteQRSize).Height(inviteQRSize).Radius(8).
			Background(t.Surface).Center().Label(msg(c, "settings.servers.pairing", nil)).
			Children(func() {
				ui.Spinner(c).Label(msg(c, "settings.servers.pairing", nil))
			})
	})
	for _, labelKey := range []string{"settings.servers.pairing", "settings.servers.inviteCode"} {
		clientui.SettingsField(c, msg(c, labelKey, nil), func() {
			ui.Box(c).FillWidth().Height(clientui.ControlHeight).Radius(6).Background(t.Surface)
		})
	}
}

// inviteCopyField renders one labelled read-only TextInput with a quiet copy
// icon button beside it on the outside right. Copy feedback swaps the icon to
// a check for inviteCopyFeedback and keeps the accessible name stable so the
// two buttons never share a label.
func (d *Desktop) inviteCopyField(c *ui.Context, inputKey, which, label, value, copyLabel string) {
	t := c.Theme()
	binding := value
	d.mu.Lock()
	var at time.Time
	seed := d.inviteLinkSeed
	if which == "code" {
		at = d.inviteCopyCodeAt
		seed = d.inviteCodeSeed
	} else {
		at = d.inviteCopyLinkAt
	}
	d.mu.Unlock()
	seedStart := seed != value

	remaining := inviteCopyFeedback - c.Now().Sub(at)
	copied := !at.IsZero() && remaining > 0
	if copied {
		c.After(remaining)
	}
	tooltip := copyLabel
	icon := icons.Copy
	iconColor := t.TextMuted
	if copied {
		tooltip = msg(c, "transcript.copied", nil)
		icon = icons.Check
		iconColor = t.Success
	}

	clientui.SettingsField(c, label, func() {
		ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
			in := ui.TextInput(c.Key(inputKey), &binding).
				Label(label).ReadOnly(true).Grow(1).Height(clientui.ControlHeight)
			if seedStart {
				// MyGo seeds a new editor's caret at buf.n, and the modal's
				// focus scope focuses this first input, revealing the link's
				// tail. Put the caret at 0 once per value so the initial view
				// starts on artemis://pair?…, then leave selection/scroll free.
				in.SetTextSelection(0, 0)
				d.mu.Lock()
				if which == "code" {
					d.inviteCodeSeed = value
				} else {
					d.inviteLinkSeed = value
				}
				d.mu.Unlock()
			}
			btn := ui.ButtonBase(c.Key(inputKey + "-copy")).
				Width(clientui.IconControlSize).Height(clientui.IconControlSize).
				Radius(6).Center().Label(copyLabel)
			clientui.Tooltip(c, btn, tooltip)
			switch {
			case btn.Pressed():
				btn.Background(t.SurfacePressed)
			case btn.Hovered():
				btn.Background(t.SurfaceHover)
			}
			btn.Children(func() {
				ui.Icon(c, icon).FontSize(14).TextColor(iconColor)
			})
			if btn.Clicked() {
				d.copyInviteValue(c, which, value)
			}
		})
	})
}

// copyInviteValue writes one invite value through MyGo's clipboard and
// records its outcome for the icon button (WriteClipboardThen's callback runs
// on the UI thread and schedules its own repaint).
func (d *Desktop) copyInviteValue(c *ui.Context, which, value string) {
	if value == "" {
		return
	}
	at := c.Now()
	d.mu.Lock()
	if which == "code" {
		d.inviteCopyCodeSq++
	} else {
		d.inviteCopyLinkSq++
	}
	seq := d.inviteCopyLinkSq
	if which == "code" {
		seq = d.inviteCopyCodeSq
	}
	d.mu.Unlock()

	c.WriteClipboardThen(value, func(err error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		cur := d.inviteCopyLinkSq
		if which == "code" {
			cur = d.inviteCopyCodeSq
		}
		if cur != seq || !d.inviteOpen {
			return
		}
		if err != nil {
			d.inviteCopyErr = err.Error()
			if which == "code" {
				d.inviteCopyCodeAt = time.Time{}
			} else {
				d.inviteCopyLinkAt = time.Time{}
			}
			return
		}
		d.inviteCopyErr = ""
		if which == "code" {
			d.inviteCopyCodeAt = at
		} else {
			d.inviteCopyLinkAt = at
		}
	})
}

func (d *Desktop) inviteQRMatrix(link string) ([][]bool, string) {
	d.mu.Lock()
	if d.inviteQRSrc == link && (d.inviteQR != nil || d.inviteQRErr != "") {
		m, e := d.inviteQR, d.inviteQRErr
		d.mu.Unlock()
		return m, e
	}
	d.mu.Unlock()

	qr, err := qrcode.New(strings.TrimSpace(link), qrcode.Medium)
	var bm [][]bool
	errText := ""
	if err != nil {
		errText = err.Error()
	} else {
		bm = qr.Bitmap() // includes the 4-module quiet zone on every side
	}
	d.mu.Lock()
	d.inviteQRSrc = link
	d.inviteQR = bm
	d.inviteQRErr = errText
	d.mu.Unlock()
	return bm, errText
}

func (d *Desktop) inviteKind() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pairKind == "" {
		return "direct"
	}
	return d.pairKind
}

func (d *Desktop) closeInviteDialog() {
	d.mu.Lock()
	d.inviteOpen = false
	d.pairBusy = false
	d.pairMintSeq++
	d.inviteQRSrc = ""
	d.inviteQR = nil
	d.inviteQRErr = ""
	d.inviteCopyErr = ""
	d.inviteCopyLinkAt = time.Time{}
	d.inviteCopyCodeAt = time.Time{}
	d.inviteCopyLinkSq++
	d.inviteCopyCodeSq++
	d.inviteLinkSeed = ""
	d.inviteCodeSeed = ""
	d.mu.Unlock()
}

// renameDialog renames a server entry or a paired device. The target and
// the draft are the dialog's state; the worker records its outcome under
// mu and the dialog closes on success.
func (d *Desktop) renameDialog(c *ui.Context) {
	t := c.Theme()
	d.mu.Lock()
	open := d.renameOpen
	err := d.renameErr
	deviceID := d.renameDeviceID
	d.mu.Unlock()
	if !open {
		return
	}
	title := msg(c, "settings.servers.renameTitle", nil)
	if deviceID != "" {
		title = msg(c, "settings.devices.renameTitle", nil)
	}

	panel, dismissed := clientui.Modal(c, "servers-rename", open, func() {
		settingsDialogFrame(c, func() {
			ui.Text(c, title).Bold().FontSize(clientui.SettingsTitleSize - 6)
			ui.TextInput(c.Key("rename-value"), &d.renameValue).
				Label(msg(c, "settings.servers.fieldName", nil)).FillWidth()
			if err != "" {
				ui.Text(c, err).TextColor(t.Danger).Role(ui.RoleAlert).
					FontSize(clientui.SettingsIntroSize)
			}
			ui.Row(c).Gap(clientui.Space8).Children(func() {
				if ui.PrimaryButton(c, msg(c, "common.save", nil)).
					Disabled(strings.TrimSpace(d.renameValue) == "").Clicked() {
					d.submitRename()
				}
				if ui.Button(c, msg(c, "common.cancel", nil)).Clicked() {
					d.mu.Lock()
					d.renameOpen = false
					d.renameErr = ""
					d.mu.Unlock()
				}
				ui.Spacer(c)
			})
		})
	})
	if dismissed {
		d.mu.Lock()
		d.renameOpen = false
		d.renameErr = ""
		d.mu.Unlock()
	}
	panel.Width(420).Label(title)
}

// openRename targets one rename: a server entry, or a device on a server.
// It runs on the UI thread; the dialog reads the draft from here.
func (d *Desktop) openRename(current, serverID, deviceID string) {
	d.mu.Lock()
	d.renameOpen = true
	d.renameErr = ""
	d.renameValue = current
	d.renameServerID = serverID
	d.renameDeviceID = deviceID
	d.mu.Unlock()
}

// submitRename applies the rename off the UI thread: the registry write,
// or the device route with the devices refetched. It runs with the draft
// copied, like every other worker.
func (d *Desktop) submitRename() {
	d.mu.Lock()
	name := strings.TrimSpace(d.renameValue)
	serverID := d.renameServerID
	deviceID := d.renameDeviceID
	d.mu.Unlock()
	go func() {
		var err error
		switch {
		case deviceID != "":
			server, serverErr := d.core.Server(serverID)
			if serverErr != nil {
				err = serverErr
				break
			}
			_, err = server.Connection().RenameDevice(context.Background(), deviceID, name)
			if err == nil {
				d.onMain(func() {
					if server, err := d.core.Server(serverID); err == nil {
						d.mu.Lock()
						delete(d.serverDevices, server.ID())
						clientcore.ResetFetchGate(&d.devicesTried, server.ID())
						d.mu.Unlock()
						d.refreshDevices(server)
					}
				})
			}
		default:
			err = d.RenameServer(serverID, name)
		}
		d.mu.Lock()
		if err != nil {
			d.renameErr = err.Error()
			d.mu.Unlock()
			d.onMain(func() {})
			return
		}
		d.renameOpen = false
		d.renameErr = ""
		d.mu.Unlock()
		d.onMain(func() {})
	}()
}

// removeServerDialog confirms a server's removal, naming what the removal
// revokes (SET-04): the local entry goes, and this client's device leaves
// the server while the token still works.
func (d *Desktop) removeServerDialog(c *ui.Context) {
	d.mu.Lock()
	open := d.removeServerOpen
	serverID := d.removeServerID
	d.mu.Unlock()
	if !open {
		return
	}
	name := d.serverDisplayName(serverID)
	panel, dismissed := clientui.Modal(c, "servers-remove", open, func() {
		settingsDialogFrame(c, func() {
			ui.Text(c, msg(c, "settings.servers.removeTitle", nil)).Bold().FontSize(clientui.SettingsTitleSize - 6)
			ui.Text(c, msg(c, "settings.servers.removeBody", map[string]any{"name": name})).
				FontSize(clientui.SettingsIntroSize).TextColor(c.Theme().TextMuted).LineHeight(24.0 / 14.0)
			ui.Row(c).Gap(clientui.Space8).Justify(ui.End).Children(func() {
				if ui.Button(c, msg(c, "common.cancel", nil)).AutoFocus().Clicked() {
					d.mu.Lock()
					d.removeServerOpen = false
					d.mu.Unlock()
				}
				if ui.Button(c, msg(c, "common.delete", nil)).TextColor(c.Theme().Danger).
					Clicked() {
					d.mu.Lock()
					d.removeServerOpen = false
					d.mu.Unlock()
					d.RemoveServer(serverID)
				}
			})
		})
	})
	if dismissed {
		d.mu.Lock()
		d.removeServerOpen = false
		d.mu.Unlock()
	}
	panel.Width(420).Label(msg(c, "settings.servers.removeTitle", nil))
}

// removeDeviceDialog confirms one device's revocation — its token stops
// working at once — or, for a device that is already revoked, the delete
// that drops its row from the list.
func (d *Desktop) removeDeviceDialog(c *ui.Context) {
	// The active server is read without d.mu held: activeServer locks the
	// same mutex, and the shell's mutex is not reentrant.
	server, _, ok := d.activeServer()
	d.mu.Lock()
	open := d.removeDeviceOpen
	serverID := ""
	if ok {
		serverID = server.ID()
	}
	deviceID := d.removeDeviceID
	name := d.removeDeviceName
	revoked := d.removeDeviceRevoked
	d.mu.Unlock()
	if !open {
		return
	}
	if !ok {
		d.mu.Lock()
		d.removeDeviceOpen = false
		d.mu.Unlock()
		return
	}
	titleKey, bodyKey, actionKey := "settings.devices.removeTitle", "settings.devices.removeBody", "settings.devices.revoke"
	if revoked {
		titleKey, bodyKey, actionKey = "settings.devices.deleteTitle", "settings.devices.deleteBody", "common.delete"
	}
	title := msg(c, titleKey, nil)
	panel, dismissed := clientui.Modal(c, "devices-remove", open, func() {
		settingsDialogFrame(c, func() {
			ui.Text(c, title).Bold().FontSize(clientui.SettingsTitleSize - 6)
			ui.Text(c, msg(c, bodyKey, map[string]any{"name": name})).
				FontSize(clientui.SettingsIntroSize).TextColor(c.Theme().TextMuted).LineHeight(24.0 / 14.0)
			ui.Row(c).Gap(clientui.Space8).Justify(ui.End).Children(func() {
				if ui.Button(c, msg(c, "common.cancel", nil)).AutoFocus().Clicked() {
					d.mu.Lock()
					d.removeDeviceOpen = false
					d.mu.Unlock()
				}
				if ui.Button(c, msg(c, actionKey, nil)).TextColor(c.Theme().Danger).
					Clicked() {
					d.mu.Lock()
					d.removeDeviceOpen = false
					d.mu.Unlock()
					if server, err := d.core.Server(serverID); err == nil {
						d.revokeDevice(server, deviceID)
					}
				}
			})
		})
	})
	if dismissed {
		d.mu.Lock()
		d.removeDeviceOpen = false
		d.mu.Unlock()
	}
	panel.Width(420).Label(title)
}

// mintPairing mints one pairing code of the requested flavor and its
// artemis://pair link, then opens the invite dialog. It runs off the UI
// thread; a sequence token discards a result whose dialog has since closed
// or started a newer mint.
func (d *Desktop) mintPairing(server *clientcore.ServerCore, kind string) {
	serverID := server.ID()
	d.mu.Lock()
	d.pairMintSeq++
	seq := d.pairMintSeq
	d.pairBusy = true
	d.pairErr = ""
	d.pairKind = kind
	d.inviteOpen = true
	d.inviteQRSrc = ""
	d.inviteQR = nil
	d.inviteQRErr = ""
	d.inviteCopyErr = ""
	d.inviteCopyLinkAt = time.Time{}
	d.inviteCopyCodeAt = time.Time{}
	d.inviteCopyLinkSq++
	d.inviteCopyCodeSq++
	d.inviteLinkSeed = ""
	d.inviteCodeSeed = ""
	d.mu.Unlock()
	go func() {
		grant, err := server.Connection().PairWithKind(context.Background(), kind)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if seq != d.pairMintSeq || !d.inviteOpen {
				return
			}
			d.pairBusy = false
			if err != nil {
				d.pairErr = err.Error()
				return
			}
			if d.pairLinks == nil {
				d.pairLinks = map[string]string{}
			}
			if d.pairCodes == nil {
				d.pairCodes = map[string]string{}
			}
			d.pairLinks[serverID] = grant.PairLink.Or("")
			d.pairCodes[serverID] = grant.Code
			if grant.PairLink.Or("") == "" {
				d.pairErr = msgNow("settings.servers.noLink", nil)
			}
		})
	}()
}

// revokeDevice revokes one paired device. It runs off the UI thread; the
// devices refetch on the outcome, and the empty repaint carries it into
// the frame the way the rename's commit does — without it the muted tile
// waits for an unrelated frame. The repaint dispatches asynchronously: a
// direct nested onMain would deadlock the headless tester, which runs
// onMain inline under the view lock.
func (d *Desktop) revokeDevice(server *clientcore.ServerCore, device string) {
	serverID := server.ID()
	go func() {
		err := server.Connection().RevokeDevice(context.Background(), device)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.devicesErr = err.Error()
				d.mu.Unlock()
				go d.onMain(func() {})
				return
			}
			d.devicesErr = ""
			delete(d.serverDevices, serverID)
			clientcore.ResetFetchGate(&d.devicesTried, serverID)
			d.mu.Unlock()
			if server, err := d.core.Server(serverID); err == nil {
				d.refreshDevices(server)
			}
			go d.onMain(func() {})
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

// relayPairLinkLabel names one pair_link selection for read-only display.
func relayPairLinkLabel(c *ui.Context, mode string) string {
	switch mode {
	case "relay":
		return msg(c, "settings.servers.relayPairRelay", nil)
	case "direct":
		return msg(c, "settings.servers.relayPairDirect", nil)
	default:
		return msg(c, "settings.servers.relayPairAuto", nil)
	}
}

// relayDialog renders one compact modal in three exclusive views, each with
// a single two-button footer (plus a header X to close):
//   - read-only (configured): borderless label/value rows, left Clear, right Edit;
//   - edit: three labelled inputs, right Cancel + Apply;
//   - clear confirmation: one consequence paragraph, right Cancel + Confirm clear.
func (d *Desktop) relayDialog(c *ui.Context) {
	server, _, ok := d.activeServer()
	d.mu.Lock()
	open := d.relayOpen
	loading := d.relayLoading
	loaded := d.relayLoaded
	editing := d.relayEditing
	clearAsk := d.relayClearAsk
	saved := d.relaySaved
	busy := d.relayBusy
	relayErr := d.relayErr
	note := d.relayNote
	ready := d.relayForm.ready(saved.Configured)
	d.mu.Unlock()
	if !open {
		return
	}
	if !ok {
		d.closeRelayDialog()
		return
	}
	t := c.Theme()
	title := msg(c, "settings.servers.relayTitle", nil)
	editMode := editing

	panel, dismissed := clientui.Modal(c, "servers-relay", open, func() {
		ui.Column(c).FillWidth().Gap(clientui.Space16).Children(func() {
			// Header: title + ghost close X.
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Text(c, title).Bold().FontSize(clientui.SettingsTitleSize - 6)
				if clientui.DialogCloseButton(c, "relay-close-icon", msg(c, "common.close", nil)) {
					d.closeRelayDialog()
				}
			})

			switch {
			case clearAsk:
				// Clear confirmation view.
				ui.Text(c, msg(c, "settings.servers.relayClearHint", nil)).
					FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted).LineHeight(24.0 / 14.0)
				if relayErr != "" {
					settingsError(c, relayErr)
				}
				ui.Row(c).FillWidth().Gap(clientui.Space8).Justify(ui.End).Children(func() {
					if ui.Button(c, msg(c, "common.cancel", nil)).Disabled(busy).Clicked() {
						d.mu.Lock()
						d.relayClearAsk = false
						d.mu.Unlock()
					}
					if ui.Button(c, msg(c, "settings.servers.relayClearConfirm", nil)).
						TextColor(t.Danger).Disabled(busy).Clicked() {
						d.clearRelay(server)
					}
				})

			case editMode:
				// Edit view: label-to-input 4 (SettingsField), field-to-field 12.
				ui.Column(c).FillWidth().Gap(clientui.Space12).Children(func() {
					urlLabel := msg(c, "settings.servers.relayFieldURL", nil)
					idLabel := msg(c, "settings.servers.relayFieldID", nil)
					tokenLabel := msg(c, "settings.servers.relayFieldToken", nil)
					clientui.SettingsField(c, urlLabel, func() {
						ui.TextInput(c.Key("relay-url"), &d.relayForm.url).
							Label(urlLabel).Placeholder(msg(c, "settings.servers.relayExampleURL", nil)).
							FillWidth().Disabled(busy)
					})
					clientui.SettingsField(c, idLabel, func() {
						ui.TextInput(c.Key("relay-id"), &d.relayForm.relayID).
							Label(idLabel).Placeholder(msg(c, "settings.servers.relayExampleID", nil)).
							FillWidth().Disabled(busy)
					})
					tokenPlaceholder := ""
					if saved.Configured {
						tokenPlaceholder = msg(c, "settings.servers.relayTokenKeep", nil)
					}
					clientui.SettingsField(c, tokenLabel, func() {
						ui.TextInput(c.Key("relay-token"), &d.relayForm.token).
							Label(tokenLabel).Placeholder(tokenPlaceholder).
							FillWidth().Password().Disabled(busy)
					})
				})
				if relayErr != "" {
					if !loaded {
						// Initial load failed: retry sits inline with its error.
						ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
							ui.Text(c, relayErr).Grow(1).TextColor(t.Danger).Role(ui.RoleAlert)
							if ui.Button(c, msg(c, "settings.servers.relayRetry", nil)).
								Disabled(busy).Clicked() {
								d.retryRelayLoad(server)
							}
						})
					} else {
						settingsError(c, relayErr)
					}
				}
				if note != "" {
					settingsSuccess(c, note)
				}
				ui.Row(c).FillWidth().Gap(clientui.Space8).Justify(ui.End).Children(func() {
					if ui.Button(c, msg(c, "common.cancel", nil)).Disabled(busy).Clicked() {
						d.cancelRelayEdit()
					}
					if ui.PrimaryButton(c, msg(c, "settings.servers.relaySet", nil)).
						Disabled(!ready || busy).Clicked() {
						d.submitRelay(server)
					}
				})

			default:
				// Read-only summary view: borderless label/value rows.
				urlVal, idVal := d.relayForm.url, d.relayForm.relayID
				ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
					clientui.KeyValueRow(c, msg(c, "settings.servers.relayFieldURL", nil), urlVal, 0)
					clientui.KeyValueRow(c, msg(c, "settings.servers.relayFieldID", nil), idVal, 0)
					clientui.KeyValueRow(c, msg(c, "settings.servers.relayFieldToken", nil), relayTokenMask, 0)
					clientui.KeyValueRow(c, msg(c, "settings.servers.relayPairLinkLabel", nil),
						relayPairLinkLabel(c, saved.PairLink), 0)
				})
				if relayErr != "" {
					settingsError(c, relayErr)
				}
				if note != "" {
					settingsSuccess(c, note)
				}
				ui.Row(c).FillWidth().Gap(clientui.Space8).Children(func() {
					if ui.Button(c, msg(c, "settings.servers.relayClearAction", nil)).
						TextColor(t.Danger).Disabled(loading || busy || !saved.Configured).Clicked() {
						d.mu.Lock()
						d.relayClearAsk = true
						d.relayNote = ""
						d.relayErr = ""
						d.mu.Unlock()
					}
					ui.Spacer(c)
					if ui.PrimaryButton(c, msg(c, "settings.servers.relayEdit", nil)).
						Disabled(loading || busy).Clicked() {
						d.beginRelayEdit()
					}
				})
			}
		})
	})
	if dismissed {
		d.closeRelayDialog()
	}
	panel.Width(420).Label(title)
}

// openRelayDialog opens the relay dialog and loads the server's current
// non-secret stanza off the UI thread.
func (d *Desktop) openRelayDialog(server *clientcore.ServerCore) {
	d.mu.Lock()
	d.relayLoadSeq++
	seq := d.relayLoadSeq
	d.relayOpen = true
	d.relayLoading = true
	d.relayLoaded = false
	d.relayEditing = false
	d.relayClearAsk = false
	d.relayBusy = false
	d.relayErr = ""
	d.relayNote = ""
	d.relaySaved = clientkit.RelayStanzaInfo{PairLink: "auto"}
	d.relayForm = relayForm{}
	d.mu.Unlock()
	d.loadRelaySettings(server, seq)
}

func (d *Desktop) retryRelayLoad(server *clientcore.ServerCore) {
	d.mu.Lock()
	d.relayLoadSeq++
	seq := d.relayLoadSeq
	d.relayLoading = true
	d.relayErr = ""
	d.mu.Unlock()
	d.loadRelaySettings(server, seq)
}

func (d *Desktop) loadRelaySettings(server *clientcore.ServerCore, seq uint64) {
	go func() {
		info, err := server.Connection().GetRelayConfig(context.Background())
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if !d.relayOpen || seq != d.relayLoadSeq {
				return
			}
			d.relayLoading = false
			if err != nil {
				d.relayLoaded = false
				d.relayEditing = true
				d.relayErr = err.Error()
				return
			}
			d.relayLoaded = true
			d.relayErr = ""
			d.applyRelayInfoLocked(info)
		})
	}()
}

// applyRelayInfoLocked records a confirmed stanza and puts the form in its
// default state: read-only with a masked token when configured, editable
// and empty when not.
func (d *Desktop) applyRelayInfoLocked(info *clientkit.RelayStanzaInfo) {
	pairLink := info.PairLink
	if pairLink == "" {
		pairLink = "auto"
	}
	d.relaySaved = clientkit.RelayStanzaInfo{
		Configured: info.Configured,
		URL:        info.URL,
		RelayID:    info.RelayID,
		Name:       info.Name,
		PairLink:   pairLink,
	}
	d.relayForm.url = info.URL
	d.relayForm.relayID = info.RelayID
	d.relayForm.token = ""
	d.relayClearAsk = false
	d.relayEditing = !info.Configured
}

func (d *Desktop) beginRelayEdit() {
	d.mu.Lock()
	d.relayEditing = true
	d.relayClearAsk = false
	d.relayErr = ""
	d.relayNote = ""
	d.relayForm.url = d.relaySaved.URL
	d.relayForm.relayID = d.relaySaved.RelayID
	d.relayForm.token = ""
	d.mu.Unlock()
}

func (d *Desktop) cancelRelayEdit() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.relaySaved.Configured {
		d.relayOpen = false
		d.relayLoadSeq++
		d.relayErr = ""
		d.relayNote = ""
		return
	}
	d.applyRelayInfoLocked(&d.relaySaved)
	d.relayErr = ""
	d.relayNote = ""
}

func (d *Desktop) closeRelayDialog() {
	d.mu.Lock()
	d.relayOpen = false
	d.relayLoadSeq++
	d.relayLoading = false
	d.relayClearAsk = false
	d.relayErr = ""
	d.relayNote = ""
	d.mu.Unlock()
}

// refreshServerMeta re-reads the server's /meta after a relay change so the
// relay invite menu item follows the capability.
func (d *Desktop) refreshServerMeta(server *clientcore.ServerCore) {
	server.Connection().Suspend()
	// The reconnect is best effort: a refusal waits for the connection's
	// own retry schedule.
	_ = server.Connection().Connect()
}

// submitRelay writes the stanza back to the server off the UI thread. On
// success it swaps the open dialog back to read-only showing the saved
// values, and wipes the token draft from memory.
func (d *Desktop) submitRelay(server *clientcore.ServerCore) {
	d.mu.Lock()
	if d.relayBusy {
		d.mu.Unlock()
		return
	}
	in := clientkit.RelayUpdateInput{
		URL:      strings.TrimSpace(d.relayForm.url),
		RelayID:  strings.TrimSpace(d.relayForm.relayID),
		Token:    strings.TrimSpace(d.relayForm.token),
		Name:     d.relaySaved.Name,
		PairLink: d.relaySaved.PairLink,
	}
	if in.PairLink == "" {
		in.PairLink = "auto"
	}
	d.relayBusy = true
	d.relayErr = ""
	d.relayNote = ""
	d.mu.Unlock()
	go func() {
		status, err := server.Connection().SetRelayConfig(context.Background(), in)
		if err == nil {
			d.refreshServerMeta(server)
		}
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.relayBusy = false
			if err != nil {
				d.relayErr = err.Error()
				return
			}
			url, relayID := in.URL, in.RelayID
			if status != nil {
				if u := status.URL.Or(""); u != "" {
					url = u
				}
				if id := status.RelayId.Or(""); id != "" {
					relayID = id
				}
			}
			d.applyRelayInfoLocked(&clientkit.RelayStanzaInfo{
				Configured: true, URL: url, RelayID: relayID, Name: in.Name, PairLink: in.PairLink,
			})
			d.relayNote = msgNow("settings.servers.relayDone", nil)
		})
	}()
}

// clearRelay removes the server's stanza off the UI thread. On success the
// server pairs direct and the dialog moves to an empty edit form.
func (d *Desktop) clearRelay(server *clientcore.ServerCore) {
	d.mu.Lock()
	if d.relayBusy {
		d.mu.Unlock()
		return
	}
	d.relayBusy = true
	d.relayErr = ""
	d.relayNote = ""
	d.mu.Unlock()
	go func() {
		_, err := server.Connection().ClearRelayConfig(context.Background())
		if err == nil {
			d.refreshServerMeta(server)
		}
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.relayBusy = false
			if err != nil {
				d.relayClearAsk = false
				d.relayErr = err.Error()
				return
			}
			d.applyRelayInfoLocked(&clientkit.RelayStanzaInfo{Configured: false, PairLink: "auto"})
			d.relayNote = msgNow("settings.servers.relayCleared", nil)
		})
	}()
}
