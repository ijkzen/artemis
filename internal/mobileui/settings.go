package mobileui

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The Settings tab: the category list at its root, one pushed page per
// category above it — the mobile twin of the desktop's navigation column
// and its detail pane (SET-01's single column). The pages' sheets mount
// beside the stack in settingsView, so an open sheet outlives the page it
// opened from until its own close, the way the desktop's dialogs do at the
// settings page's root.

// settingsView builds the Settings tab: the stack's top page, or the
// category list.
func (m *Mobile) settingsView(c *ui.Context) {
	t := c.Theme()
	category := m.topSettingsCategory()
	ui.Column(c.Key("settings-page")).Fill().Background(t.Background).Children(func() {
		if category != "" {
			m.settingsCategoryPage(c, category)
			return
		}
		m.settingsCategoryList(c)
	})
	// The stack's sheets and menus mount here, once per frame, whatever the
	// top page shows.
	m.serversSheets(c)
	m.mcpSheets(c)
	m.providerSheets(c)
	m.skillsSheets(c)
	m.commandDeleteDialog(c)
	m.agentDeleteDialog(c)
	m.tileActionSheet(c)
	// The workspace editor's sheet, mounted beside the stack like the other
	// pages' overlays: the Workspaces page's actions open it.
	m.workspaceManagementSheet(c)
}

// settingsCategoryList is the Settings tab's root page: the platform's
// grouped rows, one per category in the three groups' documented order.
func (m *Mobile) settingsCategoryList(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("settings-list")).Fill().Background(t.Background).Children(func() {
		m.pageTitleBar(c, msg(c, "settings.title", nil), nil, nil)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			// SPC-04 keeps the groups 24 apart; the platform Section owns
			// the page's 16-DIP horizontal inset, the workspace list's
			// pattern.
			ui.Column(c).Padding(4, 0, 24, 0).Gap(24).FillWidth().Children(func() {
				for _, group := range clientui.SettingsGroups {
					group := group
					mobile.Section(c, msg(c, group.TitleKey, nil), func() {
						for _, category := range group.Categories {
							category := category
							m.settingsCategoryRow(c, category)
						}
					})
				}
			})
		})
	})
}

// settingsCategoryRow is one category's row: the group's icon at its
// leading edge, the category's name, and the platform's disclosure mark.
func (m *Mobile) settingsCategoryRow(c *ui.Context, category string) {
	label := msg(c, clientui.SettingsCategoryKey(category), nil)
	row := mobile.ListRow(c.Key("settings-cat-"+category), mobile.RowOptions{
		Title: label,
		Leading: func() {
			ui.Icon(c, clientui.SettingsCategoryIcon(category)).FontSize(20).
				TextColor(c.Theme().TextMuted)
		},
		Disclosure: true,
	})
	if row.Clicked() {
		m.openSettingsCategory(category)
	}
}

// settingsCategoryPage builds one pushed category's page.
func (m *Mobile) settingsCategoryPage(c *ui.Context, category string) {
	switch category {
	case "general":
		m.generalSettingsPage(c)
	case "servers":
		m.serversSettingsPage(c)
	case "about":
		m.aboutSettingsPage(c)
	case "mcp":
		m.mcpSettingsPage(c)
	case "permissions":
		m.permissionsSettingsPage(c)
	case "providers":
		m.providersSettingsPage(c)
	case "skills":
		m.skillsSettingsPage(c)
	case "commands":
		m.commandsSettingsPage(c)
	case "agents":
		m.agentsSettingsPage(c)
	case "workspaces":
		m.workspacesSettingsPage(c)
	case "config":
		m.configSettingsPage(c)
	default:
		// The router only pushes known categories; a stale one lands back
		// on the list.
		m.closeSettingsCategory()
	}
}

// settingsPageBar is a pushed category page's top bar: the back action and
// the category's title, then the page's own trailing actions. A pushed
// page's 48-DIP action row keeps the title at the content's edge.
func (m *Mobile) settingsPageBar(c *ui.Context, category string, trailing func()) {
	backLabel := msg(c, "common.back", nil)
	title := msg(c, clientui.SettingsCategoryKey(category), nil)
	m.pageTitleBar(c, title, func() {
		if clientui.QuietIcon(c, "settings-back", backLabel, backLabel, icons.ArrowLeft,
			clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
			m.closeSettingsCategory()
		}
	}, trailing)
}

// settingsIntro is a category page's muted intro line, the desktop's
// SettingsIntro under the title. The MCP page carries none, as the
// reference's does not.
func (m *Mobile) settingsIntro(c *ui.Context, category string) {
	intro := msg(c, "settings.intro."+category, nil)
	if intro == "" || category == "mcp" {
		return
	}
	ui.Text(c, intro).TextColor(c.Theme().TextMuted).FontSize(13)
}

// The Servers page's cards, as the flat Settings tab showed them; they are
// the Servers category's page content now.

// serversSettingsPage is the Servers category's page: the saved servers and
// the active server's paired devices, the desktop page's two cards, with
// the sheets behind them.
func (m *Mobile) serversSettingsPage(c *ui.Context) {
	ui.Column(c.Key("settings-servers")).Fill().Background(c.Theme().Background).Children(func() {
		m.settingsPageBar(c, "servers", nil)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.settingsIntro(c, "servers")
				m.serversCard(c)
				m.clientsCard(c)
			})
		})
	})
}

// serversCard is card one: the saved servers, a horizontal tile list with
// its add menu. A tile's menu renames or removes it.
func (m *Mobile) serversCard(c *ui.Context) {
	t := c.Theme()
	entries := m.registry.Servers()
	ui.Column(c).Gap(8).FillWidth().Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "settings.servers.hosts", nil)).Bold().Grow(1)
			m.settingsMenuButton(c, "servers-add", msg(c, "settings.servers.add", nil), icons.Plus, func(menu *ui.Menu) {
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
						OnLongPress: func() {
							m.menuFor = "settings-server:" + entry.ID
							m.actionSheetOpen = true
						},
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
			m.settingsMenuButton(c, "devices-invite", msg(c, "settings.servers.invite", nil), icons.Plus, func(menu *ui.Menu) {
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
			m.settingsMenuButton(c, "servers-more", msg(c, "settings.servers.more", nil), icons.Ellipsis, func(menu *ui.Menu) {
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
					clientui.SettingsTile(c, "device-tile-"+string(device.id), name,
						clientui.SettingsTileOptions{
							Muted: device.revoked != 0,
							OnLongPress: func() {
								m.menuFor = "settings-device:" + serverID + ":" + string(device.id)
								m.actionSheetOpen = true
							},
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

// settingsMenuButton is a card header's menu trigger: a 44×44 icon action
// with the shared input states, the touch shape of the desktop's icon
// button (SET-07's 28×28 trigger, grown to the touch target). The icon
// names the action — a plus adds, an ellipsis opens more — as the desktop's
// triggers do.
func (m *Mobile) settingsMenuButton(c *ui.Context, key, label string, icon *ui.SVG, build func(menu *ui.Menu)) {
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
	button.Children(func() { ui.Icon(c, icon).FontSize(20).TextColor(t.TextMuted) })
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

// settingsSheet frames one form sheet over the page, the touch shape every
// settings form shares (the rename sheet's): the fit-content bottom sheet
// with the 20/600 heading, the labelled 44-DIP fields, and the touch
// buttons. A drag, a tap outside, or back closes it.
func (m *Mobile) settingsSheet(c *ui.Context, open *bool, title string, build func()) {
	clientui.MobileSheet(c, open, clientui.MobileSheetOptions{
		FitContent: true,
		MaxDetent:  0.9,
		MaxWidth:   settingsSheetMaxWidth,
		Label:      title,
	}, func() {
		ui.Column(c).Padding(clientui.Space4, clientui.Space16, clientui.Space16, clientui.Space16).
			Gap(clientui.Space12).FillWidth().Children(func() {
			ui.Text(c, title).FontSize(20 * clientui.TextScale(c)).FontWeight(600).
				Role(ui.RoleHeading).Level(2)
			build()
		})
	})
}

// settingsInput is the text input the settings sheets share: the 44-DIP
// field with 16-DIP text, one radius step under the card's. Callers add
// their layout (FillWidth in a column, Grow in a row) and key handling.
func settingsInput(c *ui.Context, key string, binding *string, label, placeholder string) ui.Element {
	return ui.TextInput(c.Key(key), binding).
		MinHeight(44).Padding(clientui.Space4, clientui.Space12).Radius(6).
		FontSize(16 * clientui.TextScale(c)).
		Label(label).Placeholder(placeholder)
}

// settingsActions are the buttons one settings sheet shares: a quiet
// cancel and the action, right-aligned at the default text size and
// stacked full-width past it (A11Y-06); either may be absent.
type settingsActions struct {
	cancelKey, cancelLabel string
	cancelDisabled         bool
	onCancel               func()
	actionKey, actionLabel string
	actionDisabled         bool
	// actionDanger colors the action's label in the danger token on the
	// neutral fill instead of the primary accent (PERM-02, COL-09).
	actionDanger bool
	onAction     func()
}

// settingsButtons renders the sheet's action row.
func settingsButtons(c *ui.Context, a settingsActions) {
	scale := clientui.TextScale(c)
	render := func(fillWidth bool) {
		if a.cancelLabel != "" {
			cancelBtn := clientui.TouchButton(c, clientui.TouchButtonOptions{
				Key: a.cancelKey, Label: a.cancelLabel, Disabled: a.cancelDisabled,
			})
			if fillWidth {
				cancelBtn.FillWidth()
			}
			if cancelBtn.Clicked() && a.onCancel != nil {
				a.onCancel()
			}
		}
		if a.actionLabel != "" {
			actionBtn := clientui.TouchButton(c, clientui.TouchButtonOptions{
				Key: a.actionKey, Label: a.actionLabel, Primary: !a.actionDanger,
				Destructive: a.actionDanger, Disabled: a.actionDisabled,
			})
			if fillWidth {
				actionBtn.FillWidth()
			}
			if actionBtn.Clicked() && a.onAction != nil {
				a.onAction()
			}
		}
	}
	if scale > 1.25 {
		ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() { render(true) })
		return
	}
	ui.Row(c).FillWidth().Justify(ui.End).Gap(clientui.Space8).Children(func() { render(false) })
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
			FontSize(13 * clientui.TextScale(c)).TextColor(t.TextMuted)
		addKeys := func(k ui.TextKey) bool {
			switch k.Key {
			case ui.KeyEnter:
				if m.addServer.complete() {
					m.submitAddServer()
				}
				return true
			case ui.KeyEscape:
				m.closeAdd()
				return true
			}
			return false
		}
		addRow := func(key string, binding *string, label, placeholder string) {
			clientui.SettingsField(c, label, func() {
				settingsInput(c, key, binding, label, placeholder).
					FillWidth().OnTextKey(addKeys)
			})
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
			ui.Text(c, err).FontSize(13 * clientui.TextScale(c)).TextColor(t.Danger).
				LineHeight(1.5).Role(ui.RoleAlert)
		}
		settingsButtons(c, settingsActions{
			cancelKey: "add-cancel", cancelLabel: msg(c, "common.cancel", nil),
			onCancel:  m.closeAdd,
			actionKey: "add-submit", actionLabel: msg(c, "settings.servers.addServer", nil),
			actionDisabled: !m.addServer.complete(),
			onAction:       m.submitAddServer,
		})
	})
}

// closeAdd drops the add sheet and its error, whatever closed it.
func (m *Mobile) closeAdd() {
	m.addOpen = false
	m.addServerErr = ""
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
			ui.Text(c, msg(c, "pair.probing", nil)).
				FontSize(13 * clientui.TextScale(c)).TextColor(t.TextMuted)
		case "claiming":
			ui.Text(c, msg(c, "pair.claiming", nil)).
				FontSize(13 * clientui.TextScale(c)).TextColor(t.TextMuted)
		case "ready":
			ui.Text(c, msg(c, "pair.identity", map[string]any{
				"server": probe.ServerVersion, "protocol": probe.ProtocolVersion,
			}))
			ui.Text(c, payload.Fingerprint).FontSize(13 * clientui.TextScale(c)).
				TextColor(t.TextMuted).SingleLine()
		case "done":
			ui.Text(c, msg(c, "pair.done", map[string]any{"name": claimed}))
		default:
			ui.Text(c, msg(c, "settings.servers.pasteHint", nil)).
				FontSize(13 * clientui.TextScale(c)).TextColor(t.TextMuted)
			clientui.SettingsField(c, msg(c, "settings.servers.pasteTitle", nil), func() {
				settingsInput(c, "paste-link", &m.pasteLink,
					msg(c, "settings.servers.pasteTitle", nil),
					msg(c, "settings.servers.pastePlaceholder", nil)).
					FillWidth().OnTextKey(func(k ui.TextKey) bool {
					switch k.Key {
					case ui.KeyEnter:
						m.connectPasteLink(c)
						return true
					case ui.KeyEscape:
						m.resetPaste()
						return true
					}
					return false
				})
			})
		}
		if pasteErr != "" && stage != "done" {
			ui.Text(c, pasteErr).FontSize(13 * clientui.TextScale(c)).TextColor(t.Danger).
				LineHeight(1.5).Role(ui.RoleAlert)
		}
		switch stage {
		case "probing", "claiming":
			// The workers own the sheet until they land.
		case "ready":
			settingsButtons(c, settingsActions{
				cancelKey: "paste-cancel", cancelLabel: msg(c, "common.cancel", nil),
				onCancel:  m.resetPaste,
				actionKey: "paste-confirm", actionLabel: msg(c, "pair.confirm", nil),
				onAction: m.claimPaste,
			})
		case "done":
			settingsButtons(c, settingsActions{
				cancelKey: "paste-close", cancelLabel: msg(c, "common.close", nil),
				onCancel: m.resetPaste,
			})
		default:
			settingsButtons(c, settingsActions{
				cancelKey: "paste-cancel", cancelLabel: msg(c, "common.cancel", nil),
				onCancel:  m.resetPaste,
				actionKey: "paste-connect", actionLabel: msg(c, "settings.servers.pasteConnect", nil),
				onAction: func() { m.connectPasteLink(c) },
			})
		}
	})
}

// connectPasteLink parses the pasted link and hands it to the probe: the
// field's Enter key and the connect button share it.
func (m *Mobile) connectPasteLink(c *ui.Context) {
	link := strings.TrimSpace(m.pasteLink)
	payload, err := clientkit.ParsePairLink(link)
	if err != nil {
		m.pasteErr = msg(c, "settings.servers.pasteInvalid", nil)
		return
	}
	m.pasteErr = ""
	m.probePaste(payload)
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
			ui.Text(c, pairErr).FontSize(13 * clientui.TextScale(c)).TextColor(c.Theme().Danger).
				LineHeight(1.5).Role(ui.RoleAlert)
		case busy:
			ui.Text(c, msg(c, "settings.servers.pairing", nil)).
				FontSize(13 * clientui.TextScale(c)).TextColor(c.Theme().TextMuted)
		default:
			m.inviteRow(c, msg(c, "settings.servers.pairing", nil), link,
				msg(c, "settings.servers.copy", nil))
			m.inviteRow(c, msg(c, "settings.servers.inviteCode", nil), code,
				msg(c, "settings.servers.copyCode", nil))
		}
		settingsButtons(c, settingsActions{
			cancelKey: "invite-close", cancelLabel: msg(c, "common.close", nil),
			onCancel: func() { m.inviteOpen = false },
		})
		_ = server
	})
}

// inviteRow is one value with its copy action.
func (m *Mobile) inviteRow(c *ui.Context, label, value, copy string) {
	clientui.SettingsField(c, label, func() {
		ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, value).FontSize(14 * clientui.TextScale(c)).
				Grow(1).Basis(0).MinWidth(0).SingleLine()
			if clientui.TouchButton(c, clientui.TouchButtonOptions{
				Key: "invite-copy-" + label, Label: copy,
			}).Clicked() {
				copyText(value)
			}
		})
	})
}

// renameSheet renames a server entry or a paired device, the sessions
// rename sheet's touch shape: a fit sheet with the labelled 44-DIP field,
// Enter to save, Escape to cancel, and the touch buttons.
func (m *Mobile) renameSheet(c *ui.Context) {
	scale := clientui.TextScale(c)
	m.mu.Lock()
	busy := m.renameBusy
	device := m.renameDeviceID != ""
	m.mu.Unlock()
	title := msg(c, "settings.servers.renameTitle", nil)
	if device {
		title = msg(c, "settings.devices.renameTitle", nil)
	}
	clientui.MobileSheet(c, &m.renameOpen, clientui.MobileSheetOptions{
		FitContent: true,
		MaxDetent:  0.9,
		MaxWidth:   settingsSheetMaxWidth,
		Label:      title,
	}, func() {
		ui.Column(c.Key("settings-rename-sheet")).FillWidth().
			Padding(clientui.Space4, clientui.Space16, clientui.Space16, clientui.Space16).
			Gap(clientui.Space12).Children(func() {
			ui.Text(c, title).FontSize(20 * scale).FontWeight(600).Role(ui.RoleHeading).Level(2)
			clientui.SettingsField(c, msg(c, "settings.servers.fieldName", nil), func() {
				input := ui.TextInput(c.Key("rename-input"), &m.renameValue).
					FillWidth().MinHeight(44).Padding(clientui.Space4, clientui.Space12).Radius(6).
					FontSize(16 * scale).Label(msg(c, "settings.servers.fieldName", nil)).
					AutoFocus().Disabled(busy).
					OnTextKey(func(k ui.TextKey) bool {
						switch k.Key {
						case ui.KeyEnter:
							m.submitRename()
							return true
						case ui.KeyEscape:
							m.closeRename()
							return true
						}
						return false
					})
				if input.Changed() {
					m.renameErr = ""
				}
			})
			if m.renameErr != "" {
				ui.Text(c, m.renameErr).FontSize(13 * scale).TextColor(c.Theme().Danger).
					LineHeight(1.5).Role(ui.RoleAlert)
			}
			settingsButtons(c, settingsActions{
				cancelKey: "rename-cancel", cancelLabel: msg(c, "common.cancel", nil),
				cancelDisabled: busy,
				onCancel:       m.closeRename,
				actionKey:      "rename-save", actionLabel: msg(c, "common.save", nil),
				actionDisabled: busy || strings.TrimSpace(m.renameValue) == "",
				onAction:       m.submitRename,
			})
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
	m.settingsConfirmOverlay(c, "servers-remove",
		msg(c, "settings.servers.removeTitle", nil),
		msg(c, "settings.servers.removeBody", map[string]any{"name": name}),
		msg(c, "common.delete", nil), true,
		func() {
			m.removeServerOpen = false
			m.RemoveServer(serverID)
		},
		func() { m.removeServerOpen = false })
}

// removeDeviceSheet confirms one device's revocation, or — for a device
// that is already revoked — the delete that drops its row from the list.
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
	revoked := m.removeDeviceRevoked
	m.mu.Unlock()
	titleKey, bodyKey, actionKey := "settings.devices.removeTitle", "settings.devices.removeBody", "settings.devices.revoke"
	if revoked {
		titleKey, bodyKey, actionKey = "settings.devices.deleteTitle", "settings.devices.deleteBody", "common.delete"
	}
	m.settingsConfirmOverlay(c, "devices-remove", msg(c, titleKey, nil),
		msg(c, bodyKey, map[string]any{"name": name}),
		msg(c, actionKey, nil), true,
		func() {
			m.removeDeviceOpen = false
			m.revokeDevice(server, deviceID)
		},
		func() { m.removeDeviceOpen = false })
}

// tileActionSheet is one settings tile's action sheet, opened by a held
// finger on the tile (LIST-04, LIST-05): the overflow menu the tile embeds
// never answers a tap on the phone, so the sheet carries the same actions
// the desktop's menus do. It renders once at the settings tab's root and
// ignores every other owner of menuFor / actionSheetOpen.
func (m *Mobile) tileActionSheet(c *ui.Context) {
	target := m.menuFor
	if !m.actionSheetOpen {
		switch {
		case strings.HasPrefix(target, settingsServerMenuPrefix),
			strings.HasPrefix(target, settingsDeviceMenuPrefix),
			strings.HasPrefix(target, settingsMCPServerMenuPre):
			m.menuFor = ""
		}
		return
	}
	switch {
	case strings.HasPrefix(target, settingsServerMenuPrefix):
		id, _ := strings.CutPrefix(target, settingsServerMenuPrefix)
		if id == "" {
			return
		}
		name := m.serverDisplayName(id)
		clientui.MobileActionSheet(c, &m.actionSheetOpen,
			clientui.MobileActionSheetOptions{Title: name},
			clientui.MobileAction{
				Label: msg(c, "common.rename", nil),
				OnTap: func() {
					if entry, ok := m.registry.Get(id); ok {
						m.openRename(entry.Name, id, "")
					}
				},
			},
			clientui.MobileAction{
				Label:       msg(c, "common.delete", nil),
				Destructive: true,
				OnTap: func() {
					m.removeServerOpen = true
					m.removeServerID = id
				},
			},
		)
	case strings.HasPrefix(target, settingsDeviceMenuPrefix):
		rest, _ := strings.CutPrefix(target, settingsDeviceMenuPrefix)
		// The server ID is a fingerprint that carries its own colon, so the
		// device rides after the last one.
		sep := strings.LastIndex(rest, ":")
		if sep < 0 {
			return
		}
		serverID, deviceID := rest[:sep], rest[sep+1:]
		if deviceID == "" {
			return
		}
		name, revoked := m.deviceTileFacts(serverID, deviceID)
		if name == "" {
			name = deviceID
		}
		actions := []clientui.MobileAction{}
		if !revoked {
			actions = append(actions,
				clientui.MobileAction{
					Label: msg(c, "common.rename", nil),
					OnTap: func() { m.openRename(name, serverID, deviceID) },
				},
				clientui.MobileAction{
					Label:       msg(c, "settings.devices.revoke", nil),
					Destructive: true,
					OnTap: func() {
						m.removeDeviceOpen = true
						m.removeDeviceID = deviceID
						m.removeDeviceName = name
					},
				},
			)
		} else {
			// A revoked device's token already stopped working; its delete
			// drops the row from the list for good.
			actions = append(actions,
				clientui.MobileAction{
					Label:       msg(c, "settings.devices.deleteTitle", nil),
					Destructive: true,
					OnTap: func() {
						m.removeDeviceOpen = true
						m.removeDeviceRevoked = true
						m.removeDeviceID = deviceID
						m.removeDeviceName = name
					},
				},
			)
		}
		clientui.MobileActionSheet(c, &m.actionSheetOpen,
			clientui.MobileActionSheetOptions{Title: name}, actions...)
	case strings.HasPrefix(target, settingsMCPServerMenuPre):
		rest, _ := strings.CutPrefix(target, settingsMCPServerMenuPre)
		sep := strings.LastIndex(rest, ":")
		if sep < 0 {
			return
		}
		workspace, name := rest[:sep], rest[sep+1:]
		if name == "" {
			return
		}
		server, _, ok := m.activeServer()
		if !ok {
			return
		}
		var actions []clientui.MobileAction
		for _, row := range m.mcpList[workspace] {
			if row.name != name {
				continue
			}
			if row.state == "ready" {
				actions = append(actions, clientui.MobileAction{
					Label: msg(c, "settings.mcp.resources.title", nil),
					OnTap: func() { m.openMCPResources(server, workspace, row.name) },
				})
			}
			enable := !row.enabled() || row.state == "needs_approval"
			label := msg(c, "settings.mcp.disable", nil)
			if enable {
				label = msg(c, "settings.mcp.enable", nil)
			}
			row := row
			actions = append(actions, clientui.MobileAction{
				Label: label,
				OnTap: func() { m.toggleMCPServer(server, workspace, row, enable) },
			})
			if row.editable() {
				actions = append(actions, clientui.MobileAction{
					Label:       msg(c, "settings.mcp.delete", nil),
					Destructive: true,
					OnTap: func() {
						m.mcpRemoveOpen = true
						m.mcpRemoveName = row.name
					},
				})
			}
			break
		}
		if len(actions) == 0 {
			return
		}
		clientui.MobileActionSheet(c, &m.actionSheetOpen,
			clientui.MobileActionSheetOptions{Title: name}, actions...)
	}
	if !m.actionSheetOpen && m.menuFor == target {
		// The sheet went away by a tap outside, drag, or Escape.
		m.menuFor = ""
	}
}

// deviceTileFacts reads one paired device's display name and revocation for
// the sheet's title and actions.
func (m *Mobile) deviceTileFacts(serverID, deviceID string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, device := range m.serverDevices[serverID] {
		if string(device.id) == deviceID {
			name := device.name
			if name == "" {
				name = string(device.id)
			}
			return name, device.revoked != 0
		}
	}
	return "", false
}
