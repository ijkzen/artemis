package ui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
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

// readonlySettings renders one read-only page: Agents, Commands, or Skills.
func (d *Desktop) readonlySettings(c *ui.Context, kind int) {
	t := c.Theme()
	switch kind {
	case readonlyAgents:
		settingsHeading(c, "settings.cat.agents")
	case readonlyCommands:
		settingsHeading(c, "settings.cat.commands")
	case readonlySkills:
		settingsHeading(c, "settings.cat.skills")
	}
	settingsNote(c, "settings.readonly", nil)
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

	// The agents the resolution carries: their IDs, models, and state.
	if kind == readonlyAgents {
		d.mu.Lock()
		agents := configAgents(doc)
		d.mu.Unlock()
		if len(agents) == 0 {
			ui.Text(c, msg(c, "settings.agents.none", nil)).TextColor(t.TextMuted)
		}
		for _, agent := range agents {
			ui.Row(c.Key("agent-" + agent.id)).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, agent.id).Grow(1)
				if agent.model != "" {
					ui.Text(c, agent.model).TextColor(t.TextMuted).FontSize(12)
				}
				if agent.disabled {
					ui.Text(c, msg(c, "settings.providers.disabled", nil)).TextColor(t.TextMuted).FontSize(12)
				}
			})
		}
	}

	// The skills the resolution enables.
	if kind == readonlySkills {
		d.mu.Lock()
		skills := configSkills(doc)
		d.mu.Unlock()
		if len(skills) == 0 {
			ui.Text(c, msg(c, "settings.skills.none", nil)).TextColor(t.TextMuted)
		}
		for i, skill := range skills {
			i, skill := i, skill
			ui.Text(c, skill).FontSize(12)
			_ = i
		}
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
		if len(commands) == 0 {
			ui.Text(c, msg(c, "settings.commands.none", nil)).TextColor(t.TextMuted)
		}
		for _, command := range commands {
			ui.Text(c, "/"+command.ID+" — "+command.Description).FontSize(12)
		}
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

// permissionsSettings is the Permissions page: the workspace's saved rules
// with their deletion — deleting a saved rule is how it is revoked.
func (d *Desktop) permissionsSettings(c *ui.Context) {
	t := c.Theme()
	settingsHeading(c, "settings.cat.permissions")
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
	ui.Text(c, msg(c, "settings.permissions.count", map[string]any{"count": len(rules)})).
		TextColor(t.TextMuted).FontSize(12)
	if len(rules) == 0 && err == "" {
		ui.Text(c, msg(c, "settings.permissions.none", nil)).TextColor(t.TextMuted)
	}
	for _, rule := range rules {
		rule := rule
		ui.Row(c.Key("rule-" + string(rule.id))).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, rule.action).FontSize(12)
			ui.Text(c, rule.resource).Grow(1).FontSize(12)
			if ui.Button(c, msg(c, "settings.permissions.delete", nil)).Clicked() {
				d.deleteSavedRule(server, workspace, string(rule.id))
			}
		})
	}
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

// mcpSettings is the MCP page: the workspace's servers with their state,
// the enable for a project server that waits for one, the disconnect and
// the delete, and the form that adds a global server.
func (d *Desktop) mcpSettings(c *ui.Context) {
	t := c.Theme()
	settingsHeading(c, "settings.cat.mcp")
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
	ui.Text(c, msg(c, "settings.mcp.title2", nil)).Bold().Role(ui.RoleHeading).Level(3)
	if len(list) == 0 && err == "" {
		ui.Text(c, msg(c, "settings.mcp.none", nil)).TextColor(t.TextMuted)
	}
	for _, entry := range list {
		entry := entry
		ui.Row(c.Key("mcp-" + entry.name)).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, entry.name).Grow(1)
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
		// The exact command or URL the server runs, element by element: the
		// enable's decision is about exactly this, never a summary.
		if len(entry.command) > 0 {
			ui.Row(c.Key("mcp-command-" + entry.name)).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, msg(c, "settings.mcp.argv", nil)).TextColor(t.TextMuted).FontSize(12)
				for i, part := range entry.command {
					i, part := i, part
					ui.Text(c, part).FontSize(12)
					_ = i
				}
			})
		}
		if entry.url != "" {
			ui.Row(c.Key("mcp-url-" + entry.name)).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, msg(c, "settings.mcp.url2", nil)).TextColor(t.TextMuted).FontSize(12)
				ui.Text(c, entry.url).FontSize(12)
			})
		}
		if entry.targetHash != "" && entry.source == "project" {
			ui.Text(c, msg(c, "settings.mcp.needsApproval", nil)+" — "+entry.targetHash).
				TextColor(t.Warning).FontSize(12)
		}
	}
	if !tried {
		d.refreshMCPSettings(server, workspace)
	}

	ui.Text(c, msg(c, "settings.mcp.add", nil)).Bold().Role(ui.RoleHeading).Level(3)
	addForm := &form
	ui.TextInput(c.Key("mcp-name"), &addForm.name).Label(msg(c, "settings.mcp.name", nil))
	kind := addForm.kind
	ui.RadioGroup(c, func() {
		ui.Row(c).Gap(12).Children(func() {
			ui.Radio(c, &kind, "stdio", "stdio")
			ui.Radio(c, &kind, "http", "http")
		})
	})
	addForm.kind = kind
	if kind == "http" {
		ui.TextInput(c.Key("mcp-url"), &addForm.url).Label(msg(c, "settings.mcp.url", nil))
	} else {
		ui.TextInput(c.Key("mcp-command"), &addForm.command).
			Label(msg(c, "settings.mcp.command", nil)).Placeholder("npx\n-y\nserver")
	}
	d.mcpForm = form
	if ui.PrimaryButton(c, msg(c, "settings.mcp.addServer", nil)).
		Disabled(strings.TrimSpace(form.name) == "" ||
			(form.kind == "http" && strings.TrimSpace(form.url) == "") ||
			(form.kind != "http" && strings.TrimSpace(form.command) == "")).Clicked() {
		d.addMCPServer(server, workspace, form)
	}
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
