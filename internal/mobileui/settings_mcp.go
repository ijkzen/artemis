// The MCP settings page: the workspace's servers as tiles with an overflow
// menu and a long-press action sheet (enable/approve, resources, failure
// details, edit, delete), a search field, and an in-place create/edit form
// with the full field set and a JSON mode. The pure form and JSON conversion
// live in clientcore so both shells write identical declarations.

package mobileui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// mobileMCPServer is one MCP server for the page, copied from the wire
// entry without protocol imports.
type mobileMCPServer struct {
	name                    string
	source                  string
	state                   string
	command                 []string
	url                     string
	err                     string
	diagnostics             string
	targetHash              string
	declaredProtocolVersion string
	isolation               string
}

// editable reports whether the server's declaration may be edited or
// deleted: only a global declaration may; a project server is file-authored.
func (r mobileMCPServer) editable() bool { return r.source == "global" }

// enabled reports the state the enable and disable actions reflect.
func (r mobileMCPServer) enabled() bool {
	if r.source == "project" {
		return r.state != "needs_approval"
	}
	return r.state != "disabled"
}

// target returns the exact endpoint the enable decision is about.
func (r mobileMCPServer) target() string {
	if len(r.command) > 0 {
		return strings.Join(r.command, " ")
	}
	return r.url
}

func mobileMCPTransport(row mobileMCPServer) string {
	switch {
	case len(row.command) > 0:
		return "stdio"
	case row.url != "":
		return "http"
	default:
		return "?"
	}
}

// settingsWorkspace resolves the workspace the data pages read: the open
// session's, or the server's first one. The MCP page and the Permissions
// page share it, the desktop's settingsWorkspace.
func (m *Mobile) settingsWorkspace(server *clientcore.ServerCore) (string, bool) {
	if _, proj, ok := m.activeSession(); ok && string(proj.Session.WorkspaceID) != "" {
		return string(proj.Session.WorkspaceID), true
	}
	workspaces := server.Workspaces()
	if len(workspaces) == 0 {
		return "", false
	}
	return string(workspaces[0].ID), true
}

func filterMobileMCPRows(list []mobileMCPServer, query string) []mobileMCPServer {
	normalized := strings.ToLower(strings.TrimSpace(query))
	if normalized == "" {
		return list
	}
	var out []mobileMCPServer
	for _, row := range list {
		parts := []string{row.name, row.state, row.source, row.target(), mobileMCPTransport(row)}
		if strings.Contains(strings.ToLower(strings.Join(parts, " ")), normalized) {
			out = append(out, row)
		}
	}
	return out
}

// mcpSettingsPage renders the listing or, while a create/edit form is open,
// the form page in its place.
func (m *Mobile) mcpSettingsPage(c *ui.Context) {
	if m.mcpFormOpen {
		m.mcpFormView(c)
		return
	}
	ui.Column(c.Key("settings-mcp")).Fill().Background(c.Theme().Background).Children(func() {
		trailing := func() {
			if server, _, ok := m.activeServer(); ok {
				if workspace, has := m.settingsWorkspace(server); has {
					label := msg(c, "settings.mcp.refresh", nil)
					if clientui.QuietIcon(c, "mcp-refresh", label, label, icons.RefreshCw,
						clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
						m.mu.Lock()
						delete(m.mcpTried, workspace)
						m.mcpErr = ""
						m.mu.Unlock()
					}
				}
			}
		}
		m.settingsPageBar(c, "mcp", trailing)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.mcpCard(c)
			})
		})
	})
}

// mcpCard lists the workspace's MCP servers with their search field and
// overflow menus.
func (m *Mobile) mcpCard(c *ui.Context) {
	t := c.Theme()
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	workspace, hasWorkspace := m.settingsWorkspace(server)
	if !hasWorkspace {
		return
	}
	m.mu.Lock()
	list := append([]mobileMCPServer(nil), m.mcpList[workspace]...)
	err := m.mcpErr
	tried := m.mcpTried[workspace]
	fetched := m.mcpFetchedStamp[workspace]
	m.mu.Unlock()

	ui.Column(c).Gap(8).FillWidth().Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).Gap(4).Children(func() {
				ui.Text(c, msg(c, "settings.mcp.label", nil)).Bold()
				ui.Text(c, msg(c, "mobile.mcp.hint", nil)).TextColor(t.TextMuted).FontSize(12)
			})
			m.settingsMenuButton(c, "mcp-add", msg(c, "settings.mcp.newServer", nil), icons.Plus, func(menu *ui.Menu) {
				if menu.Item(msg(c, "settings.mcp.new", nil)).ID("mcp-add-item").Chosen() {
					m.openMCPForm(workspace, "")
				}
			})
		})
		clientui.SearchField(c, clientui.SearchFieldOptions{
			Key:         "mcp-search",
			Query:       &m.mcpQuery,
			Label:       msg(c, "settings.mcp.search", nil),
			Placeholder: msg(c, "settings.mcp.search", nil),
			ClearLabel:  msg(c, "mobile.sessions.clearFilter", nil),
			Density:     clientui.DensityComfortable,
		})
		filtered := mcpOrderTiles(filterMobileMCPRows(list, m.mcpQuery))
		switch {
		case err != "":
			ui.Text(c, err).TextColor(t.Danger).Role(ui.RoleAlert)
		case len(list) == 0:
			ui.Column(c).Gap(4).FillWidth().Children(func() {
				ui.Text(c, msg(c, "settings.mcp.emptyTitle", nil)).FontWeight(500)
				ui.Text(c, msg(c, "settings.mcp.emptyDescription", nil)).TextColor(t.TextMuted).FontSize(13)
			})
		case len(filtered) == 0:
			ui.Text(c, msg(c, "settings.mcp.searchEmpty", nil)).TextColor(t.TextMuted)
		default:
			ui.Column(c).Gap(4).FillWidth().Children(func() {
				ui.Text(c, msg(c, "settings.mcp.count", map[string]any{"count": len(filtered)})).
					FontSize(12).TextColor(t.TextMuted)
				clientui.SettingsTileRow(c, func() {
					for _, row := range filtered {
						row := row
						actions := m.mcpMenuActions(server, workspace, row)
						clientui.SettingsTile(c, "mcp-tile-"+row.name, row.name,
							clientui.SettingsTileOptions{
								StateDot: func() { mobileMCPStateDot(c, row.state) },
								OnLongPress: func() {
									m.menuFor = "settings-mcp:" + workspace + ":" + row.name
									m.actionSheetOpen = true
								},
								Menu: func(menu *ui.Menu) {
									for _, a := range actions {
										a := a
										item := menu.Item(a.label)
										if a.destructive {
											item.Danger()
										}
										if item.Chosen() {
											a.onTap()
										}
									}
								},
								MenuKey:  "manage",
								MenuHint: msg(c, "settings.servers.manageNamed", map[string]any{"name": row.name}),
							}, func() {
								clientui.SettingsTileMeta(c, mobileMCPMeta(c, row))
								if row.source == "project" && row.state == "needs_approval" && row.target() != "" {
									clientui.SettingsTileMeta(c, row.target())
									clientui.SettingsTileMeta(c, msg(c, "settings.mcp.needsApproval", nil))
								}
								if row.state == "failed" {
									ui.Text(c, msg(c, "settings.mcp.failed", nil)).FontSize(12).
										TextColor(t.Danger).SingleLine()
								}
								if row.err != "" {
									clientui.SettingsTileMeta(c, row.err)
								}
							})
					}
				})
			})
		}
	})
	if !tried {
		m.refreshMCPServers(server, workspace)
	} else if fetched != server.MCPStamp() {
		m.refreshMCPServers(server, workspace)
	}
}

func mcpOrderTiles(list []mobileMCPServer) []mobileMCPServer {
	out := make([]mobileMCPServer, 0, len(list))
	for _, row := range list {
		if row.state == "failed" || row.state == "needs_approval" {
			out = append(out, row)
		}
	}
	for _, row := range list {
		if row.state != "failed" && row.state != "needs_approval" {
			out = append(out, row)
		}
	}
	return out
}

func mobileMCPStateDot(c *ui.Context, state string) {
	t := c.Theme()
	dot := ui.Box(c).Width(6).Height(6).Radius(3)
	switch state {
	case "ready":
		dot.Background(t.Success)
	case "connecting":
		dot.BorderWidth(1).BorderColor(t.Warning)
	case "failed":
		dot.Background(t.Danger)
	case "needs_approval":
		dot.Background(t.Warning)
	default:
		dot.BorderWidth(1).BorderColor(t.TextMuted)
	}
}

func mobileMCPMeta(c *ui.Context, row mobileMCPServer) string {
	label := msg(c, "settings.mcp.type.unknown", nil)
	switch mobileMCPTransport(row) {
	case "stdio":
		label = msg(c, "settings.mcp.type.stdio", nil)
	case "http":
		label = msg(c, "settings.mcp.type.http", nil)
	}
	if row.editable() && row.target() != "" {
		return msg(c, "settings.mcp.describe", map[string]any{"type": label, "target": row.target()})
	}
	return label
}

type mcpMenuAction struct {
	label       string
	destructive bool
	onTap       func()
}

// mcpMenuActions builds one server's actions once, shared by its overflow
// menu and its long-press action sheet so both offer the same operations.
func (m *Mobile) mcpMenuActions(server *clientcore.ServerCore, workspace string, row mobileMCPServer) []mcpMenuAction {
	var out []mcpMenuAction
	if row.editable() {
		out = append(out, mcpMenuAction{
			label: msgNow("settings.mcp.editNamed", map[string]any{"name": row.name}),
			onTap: func() { m.openMCPForm(workspace, row.name) },
		})
	}
	if row.state == "ready" {
		out = append(out, mcpMenuAction{
			label: msgNow("settings.mcp.resources.title", nil),
			onTap: func() { m.openMCPResources(server, workspace, row.name) },
		})
	}
	if row.state == "failed" || row.err != "" || row.diagnostics != "" {
		out = append(out, mcpMenuAction{
			label: msgNow("settings.mcp.failure.details", nil),
			onTap: func() {
				m.mu.Lock()
				m.mcpFailureTitle = row.name
				m.mcpFailureErr = row.err
				m.mcpFailureDiag = row.diagnostics
				m.mcpFailureOpen = true
				m.mu.Unlock()
			},
		})
	}
	enable := !row.enabled() || row.state == "needs_approval"
	label := msgNow("settings.mcp.disable", nil)
	if enable {
		label = msgNow("settings.mcp.enable", nil)
	}
	out = append(out, mcpMenuAction{
		label: label,
		onTap: func() { m.toggleMCPServer(server, workspace, row, enable) },
	})
	if row.editable() {
		out = append(out, mcpMenuAction{
			label:       msgNow("settings.mcp.delete", nil),
			destructive: true,
			onTap: func() {
				m.mu.Lock()
				m.mcpRemoveOpen = true
				m.mcpRemoveName = row.name
				m.mu.Unlock()
			},
		})
	}
	return out
}

func (m *Mobile) toggleMCPServer(server *clientcore.ServerCore, workspace string, row mobileMCPServer, enable bool) {
	m.mu.Lock()
	for i := range m.mcpList[workspace] {
		if m.mcpList[workspace][i].name == row.name {
			switch {
			case enable:
				m.mcpList[workspace][i].state = "connecting"
			case row.source == "project":
				m.mcpList[workspace][i].state = "needs_approval"
			default:
				m.mcpList[workspace][i].state = "disabled"
			}
			break
		}
	}
	m.mu.Unlock()
	go func() {
		var err error
		if enable {
			err = server.Connection().EnableMCPServer(context.Background(), workspace, row.name, row.targetHash)
		} else {
			err = server.Connection().DisableMCPServer(context.Background(), workspace, row.name)
		}
		m.mu.Lock()
		if err != nil {
			m.mcpErr = err.Error()
		} else {
			m.mcpErr = ""
			delete(m.mcpTried, workspace)
		}
		m.mu.Unlock()
		m.onMain(func() {})
	}()
}

func (m *Mobile) refreshMCPServers(server *clientcore.ServerCore, workspace string) {
	m.mu.Lock()
	if m.mcpTried == nil {
		m.mcpTried = map[string]bool{}
	}
	m.mcpTried[workspace] = true
	if m.mcpFetchedStamp == nil {
		m.mcpFetchedStamp = map[string]int64{}
	}
	m.mcpFetchedStamp[workspace] = server.MCPStamp()
	m.mu.Unlock()
	go func() {
		list, err := server.Connection().MCPServers(context.Background(), workspace)
		m.mu.Lock()
		if err != nil {
			m.mcpErr = err.Error()
			delete(m.mcpTried, workspace)
			m.mu.Unlock()
			m.onMain(func() {})
			return
		}
		m.mcpErr = ""
		rows := make([]mobileMCPServer, 0, len(list.Servers))
		for _, entry := range list.Servers {
			row := mobileMCPServer{
				name:                    entry.Name,
				source:                  string(entry.Source),
				state:                   string(entry.State),
				err:                     entry.Error.Or(""),
				diagnostics:             entry.Diagnostics.Or(""),
				targetHash:              entry.TargetHash.Or(""),
				declaredProtocolVersion: string(entry.DeclaredProtocolVersion.Or("")),
				isolation:               string(entry.Isolation.Or("")),
			}
			if len(entry.Command) > 0 {
				row.command = append([]string(nil), entry.Command...)
			}
			if url := entry.URL.Or(""); url != "" {
				row.url = url
			}
			rows = append(rows, row)
		}
		if m.mcpList == nil {
			m.mcpList = map[string][]mobileMCPServer{}
		}
		m.mcpList[workspace] = rows
		m.mu.Unlock()
		m.onMain(func() {})
	}()
}

// mcpSheets renders the MCP page's modal overlays: the removal confirmation
// and the failure details sheet.
func (m *Mobile) mcpSheets(c *ui.Context) {
	m.mcpRemoveSheet(c)
	m.mcpFailureSheet(c)
}

func (m *Mobile) mcpFailureSheet(c *ui.Context) {
	m.mu.Lock()
	open := m.mcpFailureOpen
	title := m.mcpFailureTitle
	errText := m.mcpFailureErr
	diag := m.mcpFailureDiag
	m.mu.Unlock()
	if !open {
		return
	}
	m.settingsSheet(c, &m.mcpFailureOpen, msg(c, "settings.mcp.failure.details", nil), func() {
		t := c.Theme()
		ui.Text(c, title).FontSize(16).FontWeight(600)
		ui.Scroll(c).MaxHeight(280).Children(func() {
			ui.Column(c).FillWidth().Gap(8).Children(func() {
				ui.Text(c, msg(c, "settings.mcp.failure.errorTitle", nil)).Bold().FontSize(13)
				ui.Text(c, errText).FontSize(13).TextColor(t.TextMuted)
				if diag != "" {
					ui.Text(c, msg(c, "settings.mcp.failure.diagnostics", nil)).Bold().FontSize(13)
					ui.Text(c, diag).FontSize(12).TextColor(t.TextMuted).Font("monospace")
				}
			})
		})
		settingsButtons(c, settingsActions{
			cancelKey: "mcp-failure-close", cancelLabel: msg(c, "common.close", nil),
			onCancel: func() { m.mu.Lock(); m.mcpFailureOpen = false; m.mu.Unlock() },
		})
	})
}

// openMCPForm opens the in-place form page: blank for a create, prefilled
// from the listing for a global server's edit.
func (m *Mobile) openMCPForm(workspace, name string) {
	form := clientcore.MCPFormState{Kind: "stdio", Name: name, Enabled: true}
	if name != "" {
		m.mu.Lock()
		for _, row := range m.mcpList[workspace] {
			if row.name == name && row.editable() {
				if len(row.command) > 0 {
					form.Kind = "stdio"
					form.Command = row.command[0]
					if len(row.command) > 1 {
						form.Args = strings.Join(row.command[1:], " ")
					}
				} else {
					form.Kind = "http"
					form.URL = row.url
				}
				form.ProtocolVersion = row.declaredProtocolVersion
				form.Isolation = row.isolation == "workspace"
				form.Enabled = row.enabled()
				break
			}
		}
		m.mu.Unlock()
	}
	m.mcpForm = form
	m.mcpFormEdit = name
	m.mcpFormWorkspace = workspace
	m.mcpFormOpen = true
	m.mcpFormJSON = false
	m.mcpFormJSONText = ""
	m.mcpFormAdvanced = false
	m.mcpFormBusy = false
	m.mcpFormErr = ""
	m.mcpVersionOpen = false
}

func (m *Mobile) closeMCPForm() {
	m.mcpFormOpen = false
	m.mcpFormEdit = ""
	m.mcpFormErr = ""
}

func (m *Mobile) switchMCPFormMode(to bool) {
	if to == m.mcpFormJSON {
		return
	}
	if to {
		m.mcpFormJSONText = clientcore.MCPFormToJSON(m.mcpForm)
	} else if form, errKey, _ := clientcore.MCPJSONToForm(m.mcpFormJSONText); errKey != "" {
		return
	} else {
		form.Tried = m.mcpForm.Tried
		m.mcpForm = form
	}
	m.mcpFormJSON = to
	m.mcpFormErr = ""
}

func (m *Mobile) mcpFormValid() bool {
	if m.mcpFormJSON {
		_, errKey, _ := clientcore.MCPJSONToForm(m.mcpFormJSONText)
		return errKey == ""
	}
	return clientcore.MCPFormValid(m.mcpForm)
}

const (
	mcpEnvPlaceholder     = "{\n  \"MY_API_KEY\": \"your-key\"\n}"
	mcpHeadersPlaceholder = "{\n  \"Authorization\": \"Bearer your-token\"\n}"
	mcpJSONPlaceholder    = "{\n  \"my-mcp-server\": {\n    \"type\": \"http\",\n    \"url\": \"https://example.com/mcp\"\n  }\n}"
)

// mcpFormView renders the touch form page: a back bar, the Form/JSON switch,
// a scrolling field body, and the fixed bottom action buttons.
func (m *Mobile) mcpFormView(c *ui.Context) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	editing := m.mcpFormEdit != ""
	title := msg(c, "settings.mcp.form.createTitle", nil)
	if editing {
		title = msg(c, "settings.mcp.form.editTitle", nil)
	}
	ui.Column(c.Key("mcp-form-page")).Fill().Background(t.Background).Children(func() {
		backLabel := msg(c, "common.back", nil)
		m.pageTitleBar(c, title, func() {
			if clientui.QuietIcon(c, "mcp-form-back", backLabel, backLabel, icons.ArrowLeft,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.closeMCPForm()
			}
		}, nil)
		m.mcpModeSwitch(c, scale)
		ui.Scroll(c).Grow(1).MinHeight(0).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 8, 16).Gap(12).FillWidth().Children(func() {
				if m.mcpFormJSON {
					m.mcpJSONFields(c)
				} else {
					m.mcpFormFields(c, editing)
				}
				if m.mcpFormErr != "" {
					ui.Text(c, m.mcpFormErr).FontSize(13 * scale).TextColor(t.Danger).
						Role(ui.RoleAlert).FillWidth()
				}
			})
		})
		ui.Column(c).Padding(8, 16, 16, 16).Gap(8).FillWidth().Children(func() {
			if editing {
				if clientui.TouchButton(c, clientui.TouchButtonOptions{
					Key: "mcp-form-delete", Label: msg(c, "settings.mcp.delete", nil), Destructive: true,
				}).Clicked() {
					m.mu.Lock()
					m.mcpRemoveName = m.mcpFormEdit
					m.mcpRemoveOpen = true
					m.mu.Unlock()
				}
			}
			settingsButtons(c, settingsActions{
				cancelKey: "mcp-form-cancel", cancelLabel: msg(c, "common.cancel", nil),
				onCancel:  m.closeMCPForm,
				actionKey: "mcp-form-save", actionLabel: msg(c, "common.save", nil),
				actionDisabled: m.mcpFormBusy || !m.mcpFormValid(),
				onAction: func() {
					server, _, ok := m.activeServer()
					if !ok {
						return
					}
					workspace := m.mcpFormWorkspace
					if workspace == "" {
						workspace, _ = m.settingsWorkspace(server)
					}
					m.mcpForm.Tried = true
					m.submitMCPForm(server, workspace)
				},
			})
		})
	})
}

func (m *Mobile) mcpModeSwitch(c *ui.Context, scale float32) {
	t := c.Theme()
	modes := []struct {
		key  string
		text string
		json bool
	}{
		{"form", msg(c, "settings.mcp.form.modeForm", nil), false},
		{"json", msg(c, "settings.mcp.form.modeJSON", nil), true},
	}
	ui.Row(c).Padding(8, 16, 4, 16).Gap(8).AlignItems(ui.Center).Children(func() {
		for _, mode := range modes {
			mode := mode
			segment := ui.ButtonBase(c.Key("mcp-mode-"+mode.key)).Height(44).Radius(8).Padding(0, 16).
				Justify(ui.Center).Label(mode.text)
			if mode.json == m.mcpFormJSON {
				segment.Background(t.SurfacePressed)
			}
			segment.Children(func() {
				ui.Text(c, mode.text).FontSize(14 * scale).TextColor(t.Text)
			})
			if segment.Clicked() {
				m.switchMCPFormMode(mode.json)
			}
		}
	})
}

func mcpFieldInput(c *ui.Context, key string, binding *string, label, placeholder string) ui.Element {
	return settingsInput(c, key, binding, label, placeholder).FillWidth()
}

func (m *Mobile) mcpFormFields(c *ui.Context, editing bool) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	f := &m.mcpForm
	if editing {
		ui.Text(c, msg(c, "settings.mcp.form.replaceNote", nil)).FontSize(13 * scale).
			TextColor(t.TextMuted).FillWidth()
	}
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Text(c, msg(c, "settings.mcp.form.scope", nil)).FontSize(13 * scale).TextColor(t.TextMuted)
		ui.Text(c, msg(c, "settings.mcp.form.scopeGlobal", nil)).FontSize(13 * scale)
	})
	clientui.SettingsField(c, msg(c, "settings.mcp.name", nil), func() {
		name := ui.TextInput(c.Key("mcp-form-name"), &f.Name).FillWidth().
			MinHeight(44).Padding(4, 12).Radius(6).FontSize(16 * scale).
			Label(msg(c, "settings.mcp.name", nil)).
			Placeholder(msg(c, "settings.mcp.form.namePlaceholder", nil)).Disabled(editing)
		if f.Tried && !clientcore.MCPNameValid(f.Name) {
			name.BorderColor(t.Danger)
		}
	})
	clientui.SettingsField(c, msg(c, "settings.mcp.type", nil), func() {
		ui.Row(c).Gap(8).Children(func() {
			chips := []struct {
				key   string
				label string
			}{
				{"stdio", msg(c, "settings.mcp.form.typeStdio", nil)},
				{"http", msg(c, "settings.mcp.form.typeHTTP", nil)},
			}
			for _, chip := range chips {
				chip := chip
				selected := f.Kind == chip.key
				button := ui.ButtonBase(c.Key("mcp-kind-"+chip.key)).Height(44).
					Radius(6).Padding(0, 12).Justify(ui.Center).Label(chip.label)
				if selected {
					button.Background(t.SurfacePressed)
				}
				button.Children(func() {
					ui.Text(c, chip.label).FontSize(14 * scale).TextColor(t.Text)
				})
				if button.Clicked() {
					f.Kind = chip.key
				}
			}
		})
	})
	clientui.SettingsField(c, msg(c, "settings.mcp.form.timeout", nil), func() {
		mcpFieldInput(c, "mcp-form-timeout", &f.Timeout,
			msg(c, "settings.mcp.form.timeout", nil), "30000")
	})
	clientui.SettingsField(c, msg(c, "settings.mcp.form.protocolVersion", nil), func() {
		versionItems := []clientui.SettingsSelectItem{
			{Value: "", Label: msg(c, "settings.mcp.form.protocolVersionAuto", nil)},
			{Value: "legacy", Label: msg(c, "settings.mcp.form.protocolVersionLegacy", nil)},
			{Value: "2026-07-28", Label: msg(c, "settings.mcp.form.protocolVersionModern", nil)},
		}
		clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
			Key: "mcp-form-version", Open: &m.mcpVersionOpen,
			Value: f.ProtocolVersion, Items: versionItems,
			OnPick: func(choice string) { f.ProtocolVersion = choice },
		})
	})
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Row(c).MinHeight(44).AlignItems(ui.Center).Gap(8).Children(func() {
			clientui.Switch(c.Key("mcp-form-isolation"), &f.Isolation).
				Label(msg(c, "settings.mcp.form.shareProcess", nil))
			ui.Text(c, msg(c, "settings.mcp.form.shareProcess", nil)).FontSize(14 * scale)
		})
		ui.Text(c, msg(c, "settings.mcp.form.shareProcessHint", nil)).FontSize(13 * scale).TextColor(t.TextMuted)
	})
	if f.Kind == "stdio" {
		clientui.SettingsField(c, msg(c, "settings.mcp.command", nil), func() {
			mcpFieldInput(c, "mcp-form-command", &f.Command,
				msg(c, "settings.mcp.command", nil), msg(c, "settings.mcp.form.commandPlaceholder", nil))
		})
		clientui.SettingsField(c, msg(c, "settings.mcp.form.args", nil), func() {
			mcpFieldInput(c, "mcp-form-args", &f.Args,
				msg(c, "settings.mcp.form.args", nil), msg(c, "settings.mcp.form.argsPlaceholder", nil))
		})
	} else {
		clientui.SettingsField(c, msg(c, "settings.mcp.url", nil), func() {
			mcpFieldInput(c, "mcp-form-url", &f.URL,
				msg(c, "settings.mcp.url", nil), msg(c, "settings.mcp.form.urlPlaceholder", nil))
		})
	}
	m.mcpDisclosure(c)
}

func (m *Mobile) mcpDisclosure(c *ui.Context) {
	t := c.Theme()
	f := &m.mcpForm
	labelKey, key, binding, placeholder := "settings.mcp.form.envOptional", "mcp-form-env", &f.Env, mcpEnvPlaceholder
	if f.Kind != "stdio" {
		labelKey, key, binding, placeholder = "settings.mcp.form.headersOptional", "mcp-form-headers", &f.Headers, mcpHeadersPlaceholder
	}
	label := msg(c, labelKey, nil)
	ui.Column(c).FillWidth().Gap(8).Children(func() {
		toggle := ui.ButtonBase(c.Key("mcp-disclosure")).Justify(ui.Start).Height(44).
			AlignItems(ui.Center).Gap(8).Label(label)
		toggle.Children(func() {
			ui.Icon(c, icons.ChevronDown).FontSize(14).TextColor(t.TextMuted)
			ui.Text(c, label).FontSize(14).TextColor(t.Text)
		})
		if toggle.Clicked() {
			m.mcpFormAdvanced = !m.mcpFormAdvanced
		}
		if m.mcpFormAdvanced {
			ui.TextAreaBase(c.Key(key), binding).
				MinHeight(96).FillWidth().Radius(8).
				BorderWidth(1).BorderColor(t.Border).Background(t.Background).
				FontSize(14).Font("monospace").Padding(4, 12).
				Placeholder(placeholder).Label(label)
		}
		if _, ok := clientcore.MCPStringMap(*binding); !ok {
			ui.Text(c, msg(c, "settings.mcp.form.envInvalid", nil)).
				FontSize(13).TextColor(t.Danger).Role(ui.RoleAlert)
		}
	})
}

func (m *Mobile) mcpJSONFields(c *ui.Context) {
	t := c.Theme()
	clientui.SettingsField(c, msg(c, "settings.mcp.form.fullConfig", nil), func() {
		ui.TextAreaBase(c.Key("mcp-form-json"), &m.mcpFormJSONText).
			MinHeight(240).FillWidth().Radius(8).
			BorderWidth(1).BorderColor(t.Border).Background(t.Background).
			FontSize(14).Font("monospace").Padding(8, 12).
			Placeholder(mcpJSONPlaceholder).
			Label(msg(c, "settings.mcp.form.fullConfig", nil))
	})
	ui.Text(c, msg(c, "settings.mcp.form.pasteHint", map[string]any{
		"single":  `{"server-name": {…}}`,
		"wrapped": `{"mcpServers": {"server-name": {…}}}`,
	})).FontSize(12).TextColor(t.TextMuted).FillWidth()
	if _, errKey, errArgs := clientcore.MCPJSONToForm(m.mcpFormJSONText); errKey != "" {
		ui.Text(c, msg(c, errKey, errArgs)).FontSize(13).
			TextColor(t.Danger).Role(ui.RoleAlert).FillWidth()
	}
}

// submitMCPForm creates or replaces one global declaration. An edit replaces
// the existing name explicitly and preserves its switch.
func (m *Mobile) submitMCPForm(server *clientcore.ServerCore, workspace string) {
	m.mu.Lock()
	if m.mcpFormBusy {
		m.mu.Unlock()
		return
	}
	form := m.mcpForm
	editing := m.mcpFormEdit
	jsonMode := m.mcpFormJSON
	m.mu.Unlock()
	if jsonMode {
		parsed, errKey, errArgs := clientcore.MCPJSONToForm(m.mcpFormJSONText)
		if errKey != "" {
			m.mcpFormErr = msgNow(errKey, errArgs)
			return
		}
		form = parsed
	}
	input := clientcore.MCPInputOf(form)
	input.Replace = editing != ""
	m.mu.Lock()
	if editing != "" {
		for _, row := range m.mcpList[workspace] {
			if row.name == editing {
				input.Disabled = row.state == "disabled"
				break
			}
		}
	} else if jsonMode {
		input.Disabled = !form.Enabled
	}
	m.mcpFormBusy = true
	m.mcpFormErr = ""
	m.mu.Unlock()
	go func() {
		err := server.Connection().CreateMCPServer(context.Background(), workspace, input)
		m.onMain(func() {
			m.mu.Lock()
			m.mcpFormBusy = false
			if err != nil {
				m.mcpFormErr = err.Error()
				m.mu.Unlock()
				return
			}
			m.mcpFormOpen = false
			m.mcpFormEdit = ""
			delete(m.mcpTried, workspace)
			m.mu.Unlock()
		})
	}()
}

func (m *Mobile) mcpRemoveSheet(c *ui.Context) {
	m.mu.Lock()
	if !m.mcpRemoveOpen {
		m.mu.Unlock()
		return
	}
	name := m.mcpRemoveName
	busy := m.mcpRemoveBusy
	m.mu.Unlock()
	m.settingsConfirmOverlay(c, "mcp-remove",
		msg(c, "settings.mcp.deleteConfirmTitle", map[string]any{"name": name}),
		msg(c, "settings.mcp.deleteConfirmBody", nil),
		msg(c, "settings.mcp.deleteConfirmAction", nil), true,
		func() {
			m.mu.Lock()
			if busy {
				m.mu.Unlock()
				return
			}
			m.mu.Unlock()
			m.submitMCPRemove(name)
		},
		func() {
			if !busy {
				m.mcpRemoveOpen = false
			}
		})
}

func (m *Mobile) submitMCPRemove(name string) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	workspace := m.mcpFormWorkspace
	if workspace == "" {
		var has bool
		workspace, has = m.settingsWorkspace(server)
		if !has {
			return
		}
	}
	m.mu.Lock()
	if m.mcpRemoveBusy {
		m.mu.Unlock()
		return
	}
	m.mcpRemoveBusy = true
	m.mcpRemoveOpen = false
	m.mu.Unlock()
	go func() {
		err := server.Connection().DeleteMCPServer(context.Background(), workspace, name)
		m.mu.Lock()
		m.mcpRemoveBusy = false
		if err != nil {
			m.mcpErr = err.Error()
		} else {
			m.mcpErr = ""
			m.mcpFormOpen = false
			m.mcpFormEdit = ""
			delete(m.mcpTried, workspace)
		}
		m.mu.Unlock()
		m.onMain(func() {})
	}()
}

// mobileMCPResource is one listed resource, the wire entry copied field by
// field: the shell reaches the wire through clientkit only.
type mobileMCPResource struct {
	uri         string
	name        string
	description string
	mime        string
}

// mobileMCPResourceContent is one read's first content item: the inline
// text, or the stored attachment's ID when the content was too large or
// binary.
type mobileMCPResourceContent struct {
	uri          string
	mime         string
	text         string
	attachmentID string
}

// openMCPResources opens the resources dialog on one server and starts its
// listing fetch. It runs inside the frame's click dispatch, so it must not
// wait on the main loop: the fetch's completion lands the repaint.
func (m *Mobile) openMCPResources(server *clientcore.ServerCore, workspace, name string) {
	m.mu.Lock()
	m.mcpResourcesName = name
	m.mcpResourcesServer = server
	m.mcpResourcesWS = workspace
	m.mcpResources = nil
	m.mcpResourcesErr = ""
	m.mcpResourcesTried = false
	m.mcpResourceRead = nil
	m.mcpResourceReadErr = ""
	m.mcpResourceReading = ""
	m.mu.Unlock()
	m.refreshMCPResources()
}

// refreshMCPResources fetches the open server's resource listing once per
// open: the tried mark gates it, and a failed fetch takes the mark back off.
func (m *Mobile) refreshMCPResources() {
	m.mu.Lock()
	server := m.mcpResourcesServer
	workspace := m.mcpResourcesWS
	name := m.mcpResourcesName
	if m.mcpResourcesTried || server == nil || name == "" {
		m.mu.Unlock()
		return
	}
	m.mcpResourcesTried = true
	m.mu.Unlock()
	go func() {
		list, err := server.Connection().ListMCPResources(context.Background(), workspace, name)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.mcpResourcesName != name {
				return // the dialog closed before the answer landed
			}
			if err != nil {
				m.mcpResourcesErr = err.Error()
				m.mcpResourcesTried = false
				return
			}
			rows := make([]mobileMCPResource, 0, len(list.Items))
			for _, resource := range list.Items {
				rows = append(rows, mobileMCPResource{
					uri:         resource.URI,
					name:        resource.Name,
					description: resource.Description.Or(""),
					mime:        resource.MimeType.Or(""),
				})
			}
			m.mcpResources = rows
			m.mcpResourcesErr = ""
		})
	}()
}

// readMCPResource reads one listed resource: the result's first content
// item lands in the dialog, text inline or a stored attachment's ID.
func (m *Mobile) readMCPResource(server *clientcore.ServerCore, workspace, name, uri string) {
	m.mu.Lock()
	m.mcpResourceReading = uri
	m.mcpResourceReadErr = ""
	m.mu.Unlock()
	go func() {
		contents, err := server.Connection().ReadMCPResource(context.Background(), workspace, name, uri)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.mcpResourcesName != name {
				return // the dialog closed before the answer landed
			}
			m.mcpResourceReading = ""
			if err != nil {
				m.mcpResourceReadErr = err.Error()
				return
			}
			if len(contents.Contents) == 0 {
				m.mcpResourceRead = nil
				m.mcpResourceReadErr = msgNow("settings.mcp.resources.empty", nil)
				return
			}
			item := contents.Contents[0]
			m.mcpResourceRead = &mobileMCPResourceContent{
				uri:          item.URI,
				mime:         item.MimeType.Or(""),
				text:         item.Text.Or(""),
				attachmentID: string(item.AttachmentID.Or("")),
			}
		})
	}()
}

// mcpResourcesDialogView is one server's resources over the settings tab:
// the listing with a read action per entry, and the read's text or
// attachment reference under it.
// designlint:allow raw-color: 黑 α dialog scrim 效果层，非调色板 token；2026-12-23 确认
func (m *Mobile) mcpResourcesDialogView(c *ui.Context) {
	m.mu.Lock()
	name := m.mcpResourcesName
	server := m.mcpResourcesServer
	workspace := m.mcpResourcesWS
	list := append([]mobileMCPResource(nil), m.mcpResources...)
	listErr := m.mcpResourcesErr
	tried := m.mcpResourcesTried
	read := m.mcpResourceRead
	readErr := m.mcpResourceReadErr
	reading := m.mcpResourceReading
	m.mu.Unlock()
	if name == "" {
		return
	}
	t := c.Theme()
	ui.Overlay(c, func() {
		back := ui.Box(c.Key("mcp-resources-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(ui.RGBA(0, 0, 0, 0.4)).Modal().Transition(clientui.BackdropTransition())
		card := ui.Column(c.Key("mcp-resources-card")).FillWidth().MaxHeight(520).
			Padding(16).Gap(12).Background(t.Background).Radius(10).
			Role(ui.RoleAlertDialog).Label(msg(c, "settings.mcp.resources.named", map[string]any{"name": name})).
			Transition(clientui.DialogTransition())
		card.Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
				ui.Text(c, msg(c, "settings.mcp.resources.named", map[string]any{"name": name})).
					FontSize(20 * clientui.TextScale(c)).FontWeight(600).
					Grow(1).Basis(0).MinWidth(0).SingleLine()
				closeLabel := msg(c, "settings.mcp.resources.close", nil)
				if clientui.QuietIcon(c, "mcp-resources-close", closeLabel, closeLabel, icons.Close,
					clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
					m.mu.Lock()
					m.mcpResourcesName = ""
					m.mu.Unlock()
				}
			})
			if !tried {
				m.refreshMCPResources()
			}
			ui.Scroll(c).MaxHeight(260).Children(func() {
				ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
					switch {
					case listErr != "":
						ui.Text(c, listErr).FontSize(13 * clientui.TextScale(c)).TextColor(t.Danger)
					case len(list) == 0:
						ui.Text(c, msg(c, "settings.mcp.resources.none", nil)).
							FontSize(13 * clientui.TextScale(c)).TextColor(t.TextMuted)
					default:
						for _, resource := range list {
							resource := resource
							ui.Row(c.Key("mcp-resource-" + resource.uri)).FillWidth().Gap(clientui.Space8).
								AlignItems(ui.Center).Children(func() {
								lead := ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(clientui.Space2)
								lead.Children(func() {
									title := resource.name
									if title == "" {
										title = resource.uri
									}
									ui.Text(c, title).FontSize(14 * clientui.TextScale(c)).SingleLine()
									ui.Text(c, resource.uri).FontSize(13 * clientui.TextScale(c)).
										TextColor(t.TextMuted).SingleLine()
								})
								readLabel := msg(c, "settings.mcp.resources.read", nil)
								if reading == resource.uri {
									readLabel = msg(c, "settings.mcp.resources.reading", nil)
								}
								if clientui.TouchButton(c, clientui.TouchButtonOptions{
									Key: "mcp-read-" + resource.uri, Label: readLabel,
									Disabled: reading != "",
								}).Clicked() {
									m.readMCPResource(server, workspace, name, resource.uri)
								}
							})
						}
					}
				})
			})
			m.mcpResourceReadView(c, read, readErr)
		})
		card.AttachTo(back, ui.AnchorCenter, ui.AnchorCenter)
	})
}

// mcpResourceReadView is the read's outcome under the listing: the inline
// text in a capped scroll, or the stored attachment's note.
func (m *Mobile) mcpResourceReadView(c *ui.Context, read *mobileMCPResourceContent, readErr string) {
	if readErr != "" {
		ui.Text(c, readErr).FontSize(12).TextColor(c.Theme().Danger)
		return
	}
	if read == nil {
		return
	}
	t := c.Theme()
	if read.text != "" {
		ui.Box(c).FillWidth().Radius(6).BorderWidth(1).BorderColor(t.Border).
			Background(t.Surface).Children(func() {
			ui.Scroll(c).MaxHeight(180).Children(func() {
				ui.Text(c, read.text).FontSize(12).FillWidth()
			})
		})
		return
	}
	if read.attachmentID != "" {
		ui.Text(c, msg(c, "settings.mcp.resources.attachment", map[string]any{"id": read.attachmentID})).
			FontSize(12).TextColor(t.TextMuted)
		return
	}
	ui.Text(c, msg(c, "settings.mcp.resources.empty", nil)).FontSize(12).TextColor(t.TextMuted)
}
