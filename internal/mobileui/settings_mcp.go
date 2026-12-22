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
	"github.com/ijkzen/artemis/internal/clientui/icons"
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

// mcpSettingsPage is the MCP category's page: the workspace's MCP servers
// as the tile row the card carried, with the add sheet and the removal
// confirmation behind it. The page carries no intro line, as the
// reference's does not.
func (m *Mobile) mcpSettingsPage(c *ui.Context) {
	ui.Column(c.Key("settings-mcp")).Fill().Background(c.Theme().Background).Children(func() {
		m.settingsPageBar(c, "mcp", nil)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.mcpCard(c)
			})
		})
	})
}

// mcpCard is card three: the active server's workspace MCP servers.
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
	list := m.mcpList[workspace]
	err := m.mcpErr
	tried := m.mcpTried[workspace]
	fetched := m.mcpFetchedStamp[workspace]
	m.mu.Unlock()

	ui.Column(c).Gap(8).FillWidth().Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).Gap(4).Children(func() {
				ui.Text(c, msg(c, "settings.cat.mcp", nil)).Bold()
				ui.Text(c, msg(c, "mobile.mcp.hint", nil)).TextColor(t.TextMuted).FontSize(12)
			})
			m.settingsMenuButton(c, "mcp-add", msg(c, "settings.mcp.newServer", nil), icons.Plus, func(menu *ui.Menu) {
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
							OnLongPress: func() {
								m.menuFor = "settings-mcp:" + workspace + ":" + row.name
								m.actionSheetOpen = true
							},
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
	} else if fetched != server.MCPStamp() {
		// A feed-driven MCP change — a background reconnect, another
		// client's edit — refetches the open card.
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

	m.settingsSheet(c, &m.mcpAddOpen, msg(c, "settings.mcp.form.createTitle", nil), func() {
		mcpKeys := func(k ui.TextKey) bool {
			switch k.Key {
			case ui.KeyEnter:
				if m.mcpAddComplete() {
					m.submitMCPAdd()
				}
				return true
			case ui.KeyEscape:
				m.closeMCPAdd()
				return true
			}
			return false
		}
		clientui.SettingsField(c, msg(c, "settings.mcp.name", nil), func() {
			settingsInput(c, "mcp-add-name", &m.mcpAdd.name,
				msg(c, "settings.mcp.name", nil),
				msg(c, "settings.mcp.form.namePlaceholder", nil)).FillWidth().OnTextKey(mcpKeys)
		})
		ui.Row(c).Gap(clientui.Space8).Children(func() {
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
				button := ui.ButtonBase(c.Key("mcp-kind-"+chip.key)).Height(36).
					Radius(6).Padding(0, 12).Justify(ui.Center).Label(chip.label)
				if selected {
					button.Background(t.SurfaceHover)
				}
				text := t.TextMuted
				if selected {
					text = t.Text
				}
				button.Children(func() {
					ui.Text(c, chip.label).FontSize(13 * clientui.TextScale(c)).TextColor(text)
				})
				if button.Clicked() {
					m.mcpAdd.kind = chip.key
				}
			}
			ui.Spacer(c)
		})
		if m.mcpAdd.kind == "http" {
			clientui.SettingsField(c, msg(c, "settings.mcp.url", nil), func() {
				settingsInput(c, "mcp-add-url", &m.mcpAdd.url,
					msg(c, "settings.mcp.url", nil),
					msg(c, "settings.mcp.form.urlPlaceholder", nil)).FillWidth().OnTextKey(mcpKeys)
			})
		} else {
			clientui.SettingsField(c, msg(c, "settings.mcp.command", nil), func() {
				settingsInput(c, "mcp-add-command", &m.mcpAdd.command,
					msg(c, "settings.mcp.command", nil),
					msg(c, "settings.mcp.form.commandPlaceholder", nil)).FillWidth().OnTextKey(mcpKeys)
			})
		}
		if err != "" {
			ui.Text(c, err).FontSize(13 * clientui.TextScale(c)).TextColor(t.Danger).
				LineHeight(1.5).Role(ui.RoleAlert)
		}
		settingsButtons(c, settingsActions{
			cancelKey: "mcp-add-cancel", cancelLabel: msg(c, "common.cancel", nil),
			onCancel:  m.closeMCPAdd,
			actionKey: "mcp-add-save", actionLabel: msg(c, "common.save", nil),
			actionDisabled: !m.mcpAddComplete(),
			onAction:       m.submitMCPAdd,
		})
	})
}

// closeMCPAdd drops the add sheet and its error, whatever closed it.
func (m *Mobile) closeMCPAdd() {
	m.mcpAddOpen = false
	m.mcpAddErr = ""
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
	workspace, has := m.settingsWorkspace(server)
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
	m.settingsConfirmOverlay(c, "mcp-remove",
		msg(c, "settings.mcp.deleteConfirmTitle", map[string]any{"name": name}),
		msg(c, "settings.mcp.deleteConfirmBody", nil),
		msg(c, "settings.mcp.deleteConfirmAction", nil), true,
		func() {
			m.mcpRemoveOpen = false
			m.submitMCPRemove(name)
		},
		func() { m.mcpRemoveOpen = false })
}

// submitMCPRemove removes one global declaration. It runs off the UI thread.
func (m *Mobile) submitMCPRemove(name string) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	workspace, has := m.settingsWorkspace(server)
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
