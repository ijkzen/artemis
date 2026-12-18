package ui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The read-only definition pages — Agents, Commands, and Skills — and the
// Permissions page that deletes saved rules, and the MCP page that manages
// the workspace's servers.

// The read-only pages' kinds.
const (
	readonlyAgents = iota
	readonlyCommands
	readonlySkills
)

// agentRow is one agent profile for the read-only page.
type agentRow struct {
	id       string
	model    string
	disabled bool
}

// ruleRow is one saved rule for the Permissions page.
type ruleRow struct {
	id       clientcore.ID
	action   string
	resource string
}

// mcpRow is one MCP server for the page.
type mcpRow struct {
	name       string
	source     string
	state      string
	targetHash string
	tools      int64
	command    []string
	url        string
}

// settingsWorkspaceString is the workspace the data pages read, as the
// connection's methods take it.
func (d *Desktop) settingsWorkspaceString(server *clientcore.ServerCore) (string, bool) {
	workspace, ok := d.settingsWorkspace(server)
	if !ok {
		return "", false
	}
	return string(workspace), true
}

// settingsWorkspace returns the workspace the data pages read: the open
// session's, or the server's first one.
func (d *Desktop) settingsWorkspace(server *clientcore.ServerCore) (clientcore.ID, bool) {
	if _, proj, ok := d.activeSession(); ok && string(proj.Session.WorkspaceID) != "" {
		return proj.Session.WorkspaceID, true
	}
	workspaces := server.Workspaces()
	if len(workspaces) == 0 {
		return "", false
	}
	return workspaces[0].ID, true
}

// readonlySettings renders one read-only page's list: Agents, Commands, or
// Skills.
func (d *Desktop) readonlySettings(c *ui.Context, kind int) {
	t := c.Theme()
	server, _, ok := d.activeServer()
	if !ok {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	d.mu.Lock()
	doc := d.configDoc
	err := d.configErr
	tried := d.configTried[server.ID()]
	d.mu.Unlock()
	if err != "" {
		settingsError(c, err)
	}
	if !tried {
		d.refreshConfig(server)
	}
	if doc == nil {
		ui.Text(c, "…").TextColor(t.TextMuted)
		return
	}
	settingsNote(c, "settings.readonly", nil)

	// The agents the resolution carries: their IDs, models, and state.
	if kind == readonlyAgents {
		d.mu.Lock()
		agents := configAgents(doc)
		d.mu.Unlock()
		clientui.SettingsListCard(c, func() {
			if len(agents) == 0 {
				clientui.SettingsListRow(c, clientui.SettingsListRowOptions{}, func() {
					ui.Text(c, msg(c, "settings.agents.none", nil)).TextColor(t.TextMuted).FontSize(12)
				})
			}
			for i, agent := range agents {
				agent, i := agent, i
				clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
					ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, agent.id).Grow(1).FontSize(clientui.SettingsIntroSize)
						if agent.model != "" {
							ui.Text(c, agent.model).TextColor(t.TextMuted).FontSize(12)
						}
						if agent.disabled {
							ui.Text(c, msg(c, "settings.providers.disabled", nil)).TextColor(t.TextMuted).FontSize(12)
						}
					})
				})
			}
		})
	}

	// The skills the resolution enables.
	if kind == readonlySkills {
		d.mu.Lock()
		skills := configSkills(doc)
		d.mu.Unlock()
		clientui.SettingsListCard(c, func() {
			if len(skills) == 0 {
				clientui.SettingsListRow(c, clientui.SettingsListRowOptions{}, func() {
					ui.Text(c, msg(c, "settings.skills.none", nil)).TextColor(t.TextMuted).FontSize(12)
				})
			}
			for i, skill := range skills {
				skill, i := skill, i
				clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
					ui.Text(c, skill).FontSize(clientui.SettingsIntroSize)
				})
			}
		})
	}

	// The commands of the workspace the shell is showing.
	if kind == readonlyCommands {
		workspace, hasWorkspace := d.settingsWorkspace(server)
		d.mu.Lock()
		var commands []SlashCommand
		if hasWorkspace {
			commands = d.commands[string(workspace)]
		}
		d.mu.Unlock()
		clientui.SettingsListCard(c, func() {
			if len(commands) == 0 {
				clientui.SettingsListRow(c, clientui.SettingsListRowOptions{}, func() {
					ui.Text(c, msg(c, "settings.commands.none", nil)).TextColor(t.TextMuted).FontSize(12)
				})
			}
			for i, command := range commands {
				command, i := command, i
				clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
					ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, "/"+command.ID).FontSize(clientui.SettingsIntroSize)
						ui.Text(c, command.Description).TextColor(t.TextMuted).FontSize(12).Grow(1).SingleLine()
					})
				})
			}
		})
	}
}

// configAgents reads the resolution's agents for the read-only page.
func configAgents(doc *configViewState) []agentRow {
	if len(doc.agents) == 0 {
		return nil
	}
	rows := make([]agentRow, 0, len(doc.agents))
	for id, agent := range doc.agents {
		rows = append(rows, agentRow{
			id:       id,
			model:    agent.model,
			disabled: agent.disabled,
		})
	}
	return rows
}

// configSkills reads the resolution's skill IDs.
func configSkills(doc *configViewState) []string {
	return doc.skills
}

// permissionsSettings is the Permissions page's list: the workspace's saved
// rules with their deletion — deleting a saved rule is how it is revoked.
func (d *Desktop) permissionsSettings(c *ui.Context) {
	t := c.Theme()
	server, _, ok := d.activeServer()
	if !ok {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	workspace, hasWorkspace := d.settingsWorkspaceString(server)
	d.mu.Lock()
	rules := d.rules
	err := d.rulesErr
	tried := d.rulesTried[server.ID()]
	d.mu.Unlock()
	if err != "" {
		settingsError(c, err)
	}
	if !hasWorkspace {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	clientui.SettingsListCard(c, func() {
		clientui.SettingsListRow(c, clientui.SettingsListRowOptions{}, func() {
			ui.Text(c, msg(c, "settings.permissions.count", map[string]any{"count": len(rules)})).
				TextColor(t.TextMuted).FontSize(12)
		})
		for _, rule := range rules {
			rule := rule
			clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: true}, func() {
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, rule.action).FontSize(clientui.SettingsIntroSize)
					ui.Text(c, rule.resource).Grow(1).FontSize(12).TextColor(t.TextMuted).SingleLine()
					if ui.Button(c, msg(c, "settings.permissions.delete", nil)).Clicked() {
						d.deleteSavedRule(server, workspace, string(rule.id))
					}
				})
			})
		}
		if len(rules) == 0 && err == "" {
			clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: true}, func() {
				ui.Text(c, msg(c, "settings.permissions.none", nil)).TextColor(t.TextMuted).FontSize(12)
			})
		}
	})
	if !tried {
		d.refreshRules(server, workspace)
	}
}

// refreshRules fetches the workspace's saved rules once per server.
func (d *Desktop) refreshRules(server *clientcore.ServerCore, workspace string) {
	serverID := server.ID()
	d.mu.Lock()
	if d.rulesTried == nil {
		d.rulesTried = map[string]bool{}
	}
	d.rulesTried[serverID] = true
	d.mu.Unlock()
	go func() {
		list, err := server.Connection().SavedRules(context.Background(), workspace)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if err != nil {
				d.rulesErr = err.Error()
				delete(d.rulesTried, serverID)
				return
			}
			d.rulesErr = ""
			rows := make([]ruleRow, 0, len(list.Items))
			for _, rule := range list.Items {
				rows = append(rows, ruleRow{
					id:       rule.ID,
					action:   string(rule.Action),
					resource: rule.Resource,
				})
			}
			d.rules = rows
		})
	}()
}

// deleteSavedRule revokes one saved rule by deleting it. It runs off the
// UI thread; the list refetches on the outcome.
func (d *Desktop) deleteSavedRule(server *clientcore.ServerCore, workspace, rule string) {
	serverID := server.ID()
	go func() {
		err := server.Connection().DeleteSavedRule(context.Background(), rule, workspace)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if err != nil {
				d.rulesErr = err.Error()
				return
			}
			d.rulesErr = ""
			delete(d.rulesTried, serverID)
		})
	}()
}

// mcpSettings is the MCP page's blocks: the workspace's servers with their
// state and actions, and the form that adds a global server.
func (d *Desktop) mcpSettings(c *ui.Context) {
	t := c.Theme()
	server, _, ok := d.activeServer()
	if !ok {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	workspace, hasWorkspace := d.settingsWorkspaceString(server)
	d.mu.Lock()
	list := d.mcpList
	err := d.mcpErr
	tried := d.mcpTried[server.ID()]
	form := d.mcpForm
	if d.mcpReset {
		d.mcpReset = false
		form = mcpAddForm{kind: "stdio"}
	}
	d.mu.Unlock()
	if err != "" {
		settingsError(c, err)
	}
	if !hasWorkspace {
		settingsNote(c, "settings.servers.none", nil)
		return
	}

	clientui.SettingsListCard(c, func() {
		if len(list) == 0 && err == "" {
			clientui.SettingsListRow(c, clientui.SettingsListRowOptions{}, func() {
				ui.Text(c, msg(c, "settings.mcp.none", nil)).TextColor(t.TextMuted).FontSize(12)
			})
		}
		for i, entry := range list {
			entry, i := entry, i
			clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
				ui.Column(c).FillWidth().Gap(4).Children(func() {
					ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, entry.name).Grow(1).FontSize(clientui.SettingsIntroSize)
						if entry.source == "project" {
							ui.Text(c, msg(c, "settings.providers.project", nil)).TextColor(t.TextMuted).FontSize(12)
						}
						ui.Text(c, entry.state).TextColor(t.TextMuted).FontSize(12)
						if ui.Button(c, msg(c, "settings.mcp.enable", nil)).Clicked() {
							d.enableMCPServer(server, workspace, entry)
						}
						if ui.Button(c, msg(c, "settings.mcp.disable", nil)).Clicked() {
							d.disableMCPServer(server, workspace, entry.name)
						}
						if entry.source != "project" {
							if ui.Button(c, msg(c, "settings.mcp.delete", nil)).Clicked() {
								d.deleteMCPServer(server, workspace, entry.name)
							}
						}
					})
					// The exact command or URL the server runs, element by
					// element: the enable's decision is about exactly this,
					// never a summary.
					if len(entry.command) > 0 {
						ui.Row(c.Key("mcp-command-" + entry.name)).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Text(c, msg(c, "settings.mcp.argv", nil)).TextColor(t.TextMuted).FontSize(12)
							ui.Text(c, strings.Join(entry.command, " ")).FontSize(12).Grow(1).SingleLine()
						})
					}
					if entry.url != "" {
						ui.Row(c.Key("mcp-url-" + entry.name)).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Text(c, msg(c, "settings.mcp.url2", nil)).TextColor(t.TextMuted).FontSize(12)
							ui.Text(c, entry.url).FontSize(12).Grow(1).SingleLine()
						})
					}
					if entry.targetHash != "" && entry.source == "project" {
						ui.Text(c, msg(c, "settings.mcp.needsApproval", nil)+" — "+entry.targetHash).
							TextColor(t.Warning).FontSize(12)
					}
				})
			})
		}
	})
	if !tried {
		d.refreshMCPSettings(server, workspace)
	}

	// The add form: a draft card whose kind is the shared select.
	clientui.SettingsCard(c, func() {
		clientui.SettingsRow(c, msg(c, "settings.mcp.name", nil), clientui.SettingsRowOptions{
			Control: func() {
				ui.TextInput(c.Key("mcp-name"), &form.name).
					Label(msg(c, "settings.mcp.name", nil)).FillWidth()
			},
		})
		clientui.SettingsRow(c, msg(c, "settings.mcp.kind", nil), clientui.SettingsRowOptions{
			TopDivider: true,
			Control: func() {
				kindItems := []clientui.SettingsSelectItem{
					{Value: "stdio", Label: "stdio"},
					{Value: "http", Label: "http"},
				}
				clientui.SettingsSelect(c, "mcp-kind", &d.mcpKindSelectOpen,
					clientui.SettingsSelectWidth, form.kind, kindItems, func(choice string) {
						form.kind = choice
					})
			},
		})
		if form.kind == "http" {
			clientui.SettingsRow(c, msg(c, "settings.mcp.url", nil), clientui.SettingsRowOptions{
				TopDivider: true,
				Control: func() {
					ui.TextInput(c.Key("mcp-url"), &form.url).
						Label(msg(c, "settings.mcp.url", nil)).FillWidth()
				},
			})
		} else {
			clientui.SettingsRow(c, msg(c, "settings.mcp.command", nil), clientui.SettingsRowOptions{
				TopDivider: true,
				Control: func() {
					ui.TextInput(c.Key("mcp-command"), &form.command).
						Label(msg(c, "settings.mcp.command", nil)).Placeholder("npx\n-y\nserver").FillWidth()
				},
			})
		}
		if ui.PrimaryButton(c, msg(c, "settings.mcp.addServer", nil)).
			Disabled(strings.TrimSpace(form.name) == "" ||
				(form.kind == "http" && strings.TrimSpace(form.url) == "") ||
				(form.kind != "http" && strings.TrimSpace(form.command) == "")).Clicked() {
			d.addMCPServer(server, workspace, form)
		}
	})
	d.mcpForm = form
}

// mcpAddForm are the MCP page's add-form fields, owned by the UI thread.
type mcpAddForm struct {
	name    string
	kind    string
	command string
	url     string
}

// refreshMCPSettings fetches the workspace's MCP servers once per server.
func (d *Desktop) refreshMCPSettings(server *clientcore.ServerCore, workspace string) {
	serverID := server.ID()
	d.mu.Lock()
	if d.mcpTried == nil {
		d.mcpTried = map[string]bool{}
	}
	d.mcpTried[serverID] = true
	d.mu.Unlock()
	go func() {
		list, err := server.Connection().MCPServers(context.Background(), workspace)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if err != nil {
				d.mcpErr = err.Error()
				delete(d.mcpTried, serverID)
				return
			}
			d.mcpErr = ""
			rows := make([]mcpRow, 0, len(list.Servers))
			for _, entry := range list.Servers {
				rows = append(rows, mcpRow{
					name:       entry.Name,
					source:     string(entry.Source),
					state:      string(entry.State),
					targetHash: entry.TargetHash.Or(""),
					tools:      entry.ToolCount,
					command:    entry.Command,
					url:        entry.URL.Or(""),
				})
			}
			d.mcpList = rows
		})
	}()
}

// enableMCPServer enables a project server with the target hash the listing
// reported. It runs off the UI thread; the list refetches.
func (d *Desktop) enableMCPServer(server *clientcore.ServerCore, workspace string, entry mcpRow) {
	serverID := server.ID()
	go func() {
		err := server.Connection().EnableMCPServer(context.Background(), workspace, entry.name, entry.targetHash)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.mcpErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.mcpErr = ""
			delete(d.mcpTried, serverID)
			d.mu.Unlock()
		})
	}()
}

// disableMCPServer disconnects one server. It runs off the UI thread.
func (d *Desktop) disableMCPServer(server *clientcore.ServerCore, workspace string, name string) {
	serverID := server.ID()
	go func() {
		err := server.Connection().DisableMCPServer(context.Background(), workspace, name)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.mcpErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.mcpErr = ""
			delete(d.mcpTried, serverID)
			d.mu.Unlock()
		})
	}()
}

// deleteMCPServer removes one global server declaration. It runs off the
// UI thread.
func (d *Desktop) deleteMCPServer(server *clientcore.ServerCore, workspace string, name string) {
	serverID := server.ID()
	go func() {
		err := server.Connection().DeleteMCPServer(context.Background(), workspace, name)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.mcpErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.mcpErr = ""
			delete(d.mcpTried, serverID)
			d.mu.Unlock()
		})
	}()
}

// addMCPServer writes one global server declaration from the form. It runs
// off the UI thread.
func (d *Desktop) addMCPServer(server *clientcore.ServerCore, workspace string, form mcpAddForm) {
	input := clientkit.MCPServerInput{
		Name: strings.TrimSpace(form.name),
		Kind: form.kind,
		URL:  strings.TrimSpace(form.url),
	}
	if form.kind != "http" {
		for _, line := range strings.Split(form.command, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				input.Command = append(input.Command, line)
			}
		}
	}
	serverID := server.ID()
	go func() {
		err := server.Connection().CreateMCPServer(context.Background(), workspace, input)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.mcpErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.mcpErr = ""
			d.mcpReset = true
			delete(d.mcpTried, serverID)
			d.mu.Unlock()
		})
	}()
}
