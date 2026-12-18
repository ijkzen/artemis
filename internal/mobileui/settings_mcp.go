// The MCP settings card: the active server's workspace servers as tiles —
// the transport and target as the meta lines, the state as the tile's dot,
// the enable and delete in each tile's menu — with the add sheet and the
// removal confirmation behind them.

package mobileui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// mobileMCPServer is one MCP server for the card, the wire entry copied
// field by field: the shell reaches the wire through clientkit only.
type mobileMCPServer struct {
	name       string
	source     string
	state      string
	command    []string
	url        string
	targetHash string
}

// editable reports whether the tile's menu may delete the server: only a
// global declaration may; a project server is file-authored.
func (r mobileMCPServer) editable() bool { return r.source == "global" }

// enabled reports the state the menu's enable and disable reflect: a
// global server runs unless it was switched off, and a project server
// runs only after its recorded enable.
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

// mobileMCPServerForm is the add sheet's fields, owned by the UI thread
// through the sheet's bindings.
type mobileMCPServerForm struct {
	name    string
	kind    string
	command string
	url     string
}

// mcpWorkspace resolves the workspace the card reads: the open session's,
// or the server's first one.
func (m *Mobile) mcpWorkspace(server *clientcore.ServerCore) (string, bool) {
	if _, proj, ok := m.activeSession(); ok && string(proj.Session.WorkspaceID) != "" {
		return string(proj.Session.WorkspaceID), true
	}
	workspaces := server.Workspaces()
	if len(workspaces) == 0 {
		return "", false
	}
	return string(workspaces[0].ID), true
}

// mcpCard is card three: the active server's workspace MCP servers.
func (m *Mobile) mcpCard(c *ui.Context) {
	t := c.Theme()
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	workspace, hasWorkspace := m.mcpWorkspace(server)
	if !hasWorkspace {
		return
	}
	m.mu.Lock()
	list := m.mcpList[workspace]
	err := m.mcpErr
	tried := m.mcpTried[workspace]
	m.mu.Unlock()

	ui.Column(c).Gap(8).FillWidth().Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).Gap(4).Children(func() {
				ui.Text(c, msg(c, "settings.cat.mcp", nil)).Bold()
				ui.Text(c, msg(c, "mobile.mcp.hint", nil)).TextColor(t.TextMuted).FontSize(12)
			})
			m.settingsMenuButton(c, "mcp-add", msg(c, "settings.mcp.newServer", nil), func(menu *ui.Menu) {
				if menu.Item(msg(c, "settings.mcp.new", nil)).ID("mcp-add-item").Chosen() {
					m.mcpAdd = mobileMCPServerForm{kind: "stdio"}
					m.mcpAddErr = ""
					m.mcpAddOpen = true
				}
			})
		})
		switch {
		case err != "":
			ui.Text(c, err).TextColor(t.Danger)
		case len(list) == 0:
			ui.Text(c, msg(c, "settings.mcp.emptyTitle", nil)).TextColor(t.TextMuted)
		default:
			clientui.SettingsTileRow(c, func() {
				for _, row := range mcpOrderTiles(list) {
					row := row
					clientui.SettingsTile(c, "mcp-tile-"+row.name, row.name,
						clientui.SettingsTileOptions{
							StateDot: func() { mobileMCPStateDot(c, row.state) },
							Menu:     m.mcpTileMenu(c, server, workspace, row),
							MenuKey:  "manage",
							MenuHint: msg(c, "settings.mcp.editNamed", map[string]any{"name": row.name}),
						}, func() {
							clientui.SettingsTileMeta(c, mobileMCPMeta(c, row))
							if row.source == "project" && row.state == "needs_approval" && row.target() != "" {
								clientui.SettingsTileMeta(c, row.target())
								clientui.SettingsTileMeta(c, msg(c, "settings.mcp.needsApproval", nil))
							}
						})
				}
			})
		}
	})
	if !tried {
		m.refreshMCPServers(server, workspace)
	}
}

// mcpOrderTiles puts the tiles that need a decision — failed and pending
// project servers — ahead of the rest, which keep their name order.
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

// mobileMCPStateDot is the tile's state dot: filled in the state's color,
// hollow while connecting or switched off, so the shape reads too.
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

// mobileMCPMeta is the tile's transport line: the transport plus the
// target for a global server, the transport alone for a project one.
func mobileMCPMeta(c *ui.Context, row mobileMCPServer) string {
	label := msg(c, "settings.mcp.type.unknown", nil)
	switch {
	case len(row.command) > 0:
		label = msg(c, "settings.mcp.type.stdio", nil)
	case row.url != "":
		label = msg(c, "settings.mcp.type.http", nil)
	}
	if row.editable() && row.target() != "" {
		return msg(c, "settings.mcp.describe", map[string]any{"type": label, "target": row.target()})
	}
	return label
}

// mcpTileMenu is one tile's menu: the enable or disable the state reflects,
// and, for a global declaration, the delete.
func (m *Mobile) mcpTileMenu(c *ui.Context, server *clientcore.ServerCore, workspace string, row mobileMCPServer) func(menu *ui.Menu) {
	return func(menu *ui.Menu) {
		if !row.enabled() || row.state == "needs_approval" {
			if menu.Item(msg(c, "settings.mcp.enable", nil)).
				ID("mcp-enable-" + row.name).Chosen() {
				m.toggleMCPServer(server, workspace, row, true)
			}
		} else {
			if menu.Item(msg(c, "settings.mcp.disable", nil)).
				ID("mcp-disable-" + row.name).Chosen() {
				m.toggleMCPServer(server, workspace, row, false)
			}
		}
		if row.editable() {
			menu.Separator()
			if menu.Item(msg(c, "settings.mcp.delete", nil)).
				ID("mcp-remove-" + row.name).Danger().Chosen() {
				m.mcpRemoveOpen = true
				m.mcpRemoveName = row.name
			}
		}
	}
}

// toggleMCPServer applies one menu action. The listing's state flips at
// once so the tile reflects it, and the refetch carries the server's
// truth; the connect endpoint approves a pending project server when the
// state asks for it.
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

// refreshMCPServers fetches the workspace's MCP servers once per workspace.
func (m *Mobile) refreshMCPServers(server *clientcore.ServerCore, workspace string) {
	m.mu.Lock()
	if m.mcpTried == nil {
		m.mcpTried = map[string]bool{}
	}
	m.mcpTried[workspace] = true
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
				name:       entry.Name,
				source:     string(entry.Source),
				state:      string(entry.State),
				targetHash: entry.TargetHash.Or(""),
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

// mcpSheets renders the MCP card's sheets while they are open: the add
// form and the removal confirmation.
func (m *Mobile) mcpSheets(c *ui.Context) {
	m.mcpAddSheet(c)
	m.mcpRemoveSheet(c)
}

// mcpAddSheet is the add form: the name, the transport's two chips, and
// the transport's field — a single command line the server reads as argv.
func (m *Mobile) mcpAddSheet(c *ui.Context) {
	t := c.Theme()
	// A completed add closes the sheet before the fields are bound.
	m.mu.Lock()
	if m.mcpAddDone {
		m.mcpAdd = mobileMCPServerForm{}
		m.mcpAddDone = false
		m.mcpAddOpen = false
	}
	err := m.mcpAddErr
	m.mu.Unlock()

	m.settingsSheet(c, "mcp-add", &m.mcpAddOpen, msg(c, "settings.mcp.form.createTitle", nil), func() {
		ui.TextInput(c.Key("mcp-add-name"), &m.mcpAdd.name).
			Label(msg(c, "settings.mcp.name", nil)).
			Placeholder(msg(c, "settings.mcp.form.namePlaceholder", nil)).FillWidth()
		ui.Row(c).Gap(8).Children(func() {
			chips := []struct {
				key   string
				label string
			}{
				{"stdio", msg(c, "settings.mcp.type.stdio", nil)},
				{"http", msg(c, "settings.mcp.form.typeHTTP", nil)},
			}
			for _, chip := range chips {
				chip := chip
				selected := m.mcpAdd.kind == chip.key
				button := ui.ButtonBase(c.Key("mcp-kind-"+chip.key)).Height(32).
					Radius(6).Padding(0, 10).Justify(ui.Center).Label(chip.label)
				if selected {
					button.Background(t.SurfaceHover)
				}
				text := t.TextMuted
				if selected {
					text = t.Text
				}
				button.Children(func() {
					ui.Text(c, chip.label).FontSize(12).TextColor(text)
				})
				if button.Clicked() {
					m.mcpAdd.kind = chip.key
				}
			}
			ui.Spacer(c)
		})
		if m.mcpAdd.kind == "http" {
			ui.TextInput(c.Key("mcp-add-url"), &m.mcpAdd.url).
				Label(msg(c, "settings.mcp.url", nil)).
				Placeholder(msg(c, "settings.mcp.form.urlPlaceholder", nil)).FillWidth()
		} else {
			ui.TextInput(c.Key("mcp-add-command"), &m.mcpAdd.command).
				Label(msg(c, "settings.mcp.command", nil)).
				Placeholder(msg(c, "settings.mcp.form.commandPlaceholder", nil)).FillWidth()
		}
		if err != "" {
			ui.Text(c, err).TextColor(t.Danger).Role(ui.RoleAlert)
		}
		ui.Row(c).Gap(8).Children(func() {
			if ui.Button(c, msg(c, "common.save", nil)).
				Disabled(!m.mcpAddComplete()).Clicked() {
				m.submitMCPAdd()
			}
			if ui.Button(c, msg(c, "common.cancel", nil)).Clicked() {
				m.mcpAddOpen = false
				m.mcpAddErr = ""
			}
			ui.Spacer(c)
		})
	})
}

// mcpAddComplete reports whether the draft may leave the sheet.
func (m *Mobile) mcpAddComplete() bool {
	if strings.TrimSpace(m.mcpAdd.name) == "" {
		return false
	}
	if m.mcpAdd.kind == "http" {
		return strings.TrimSpace(m.mcpAdd.url) != ""
	}
	return strings.TrimSpace(m.mcpAdd.command) != ""
}

// submitMCPAdd writes one global declaration from the sheet. It runs off
// the UI thread; the card refetches on the outcome.
func (m *Mobile) submitMCPAdd() {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	workspace, has := m.mcpWorkspace(server)
	if !has {
		return
	}
	m.mu.Lock()
	form := m.mcpAdd
	m.mcpAddDone = false
	m.mcpAddErr = ""
	m.mu.Unlock()
	input := clientkit.MCPServerInput{
		Name: strings.TrimSpace(form.name),
		Kind: form.kind,
	}
	if form.kind == "http" {
		input.URL = strings.TrimSpace(form.url)
	} else {
		input.Command = strings.Fields(form.command)
	}
	go func() {
		err := server.Connection().CreateMCPServer(context.Background(), workspace, input)
		m.mu.Lock()
		if err != nil {
			m.mcpAddErr = err.Error()
			m.mu.Unlock()
			m.onMain(func() {})
			return
		}
		m.mcpAddDone = true
		delete(m.mcpTried, workspace)
		m.mu.Unlock()
		m.onMain(func() {})
	}()
}

// mcpRemoveSheet confirms a global declaration's removal, naming the
// server that stops running everywhere.
func (m *Mobile) mcpRemoveSheet(c *ui.Context) {
	if !m.mcpRemoveOpen {
		return
	}
	name := m.mcpRemoveName
	t := c.Theme()
	ui.Overlay(c, func() {
		back := ui.Box(c.Key("mcp-remove-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(ui.RGBA(0, 0, 0, 0.4)).Modal().Transition(clientui.BackdropTransition())
		card := ui.Column(c.Key("mcp-remove-card")).MaxWidth(420).Padding(12, 16).Gap(8).
			Background(t.Background).Radius(10).Role(ui.RoleAlertDialog).
			Label(msg(c, "settings.mcp.deleteConfirmTitle", map[string]any{"name": name})).
			Transition(clientui.DialogTransition())
		card.Children(func() {
			ui.Text(c, msg(c, "settings.mcp.deleteConfirmTitle", map[string]any{"name": name})).Bold()
			ui.Text(c, msg(c, "settings.mcp.deleteConfirmBody", nil)).
				TextColor(t.TextMuted).FontSize(12)
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, msg(c, "common.cancel", nil)).Clicked() {
					m.mcpRemoveOpen = false
				}
				if ui.Button(c, msg(c, "settings.mcp.deleteConfirmAction", nil)).
					TextColor(t.Danger).Clicked() {
					m.mcpRemoveOpen = false
					m.submitMCPRemove(name)
				}
			})
		})
		card.AttachTo(back, ui.AnchorCenter, ui.AnchorCenter)
	})
}

// submitMCPRemove removes one global declaration. It runs off the UI thread.
func (m *Mobile) submitMCPRemove(name string) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	workspace, has := m.mcpWorkspace(server)
	if !has {
		return
	}
	go func() {
		err := server.Connection().DeleteMCPServer(context.Background(), workspace, name)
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
