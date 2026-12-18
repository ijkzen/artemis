// The Agents settings page: the workspace's resolved agent profiles in three
// groups — built-in, project, and user — with the user agent files editable.
// A user file row opens the edit dialog, toggles through the global config's
// disabled list, and deletes with a confirmation; the built-in, project, and
// inline configuration rows are read-only.

package ui

import (
	"context"
	"regexp"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// agentView is one resolved agent profile's listing state, the wire entry the
// page groups and renders.
type agentView struct {
	id          string
	name        string
	description string
	model       string
	mode        string
	prompt      string
	tools       []string
	denyTools   []string
	builtin     bool
	scope       string
	source      string
	path        string
	enabled     bool
}

// editable reports whether the profile is a global agent definition file the
// page may edit, toggle, or delete.
func (a agentView) editable() bool {
	return a.source == "file" && a.scope == "global"
}

// agentGroups is the page's three groups, in their fixed order.
type agentGroups struct {
	builtin []agentView
	project []agentView
	user    []agentView
}

// groupAgents splits the listing into the three groups. The user group holds
// the global agent files plus the inline configuration agents, both authored
// by the user; only the files are editable.
func groupAgents(items []agentView) agentGroups {
	var groups agentGroups
	for _, agent := range items {
		switch {
		case agent.source == "builtin":
			groups.builtin = append(groups.builtin, agent)
		case agent.scope == "project":
			groups.project = append(groups.project, agent)
		default:
			groups.user = append(groups.user, agent)
		}
	}
	return groups
}

// agentNamePattern is the name the server accepts, checked locally so an
// invalid draft never leaves the dialog.
var agentNamePattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// agentEditForm is the edit dialog's fields, owned by the UI thread.
type agentEditForm struct {
	name        string
	description string
	mode        string
	model       string
	tools       string
	prompt      string
	tried       bool
}

// valid reports whether the draft may leave the dialog, by the server's name
// rules.
func (f agentEditForm) valid() bool {
	return len(f.name) >= 3 && len(f.name) <= 50 && agentNamePattern.MatchString(f.name) &&
		strings.TrimSpace(f.description) != "" && strings.TrimSpace(f.prompt) != ""
}

// agentsSettings is the Agents page: the create and edit views replace the
// listing in place, as the reference's form view does — a breadcrumb back to
// the list, never a dialog.
func (d *Desktop) agentsSettings(c *ui.Context) {
	if d.agentFormOpen {
		d.agentFormPage(c)
		return
	}
	t := c.Theme()
	server, _, ok := d.activeServer()
	if !ok {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	workspace, hasWorkspace := d.settingsWorkspaceString(server)
	if !hasWorkspace {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	d.mu.Lock()
	tried := d.agentTried[workspace]
	list := d.agentList[workspace]
	err := d.agentErr
	d.mu.Unlock()
	if err != "" {
		settingsError(c, err)
	}
	groups := groupAgents(list)
	ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
		ui.Text(c, msg(c, "settings.agents.count", map[string]any{"count": len(list)})).
			FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted)
		ui.Spacer(c)
		if ui.PrimaryButton(c, msg(c, "settings.agents.new", nil)).Clicked() {
			d.openAgentForm("")
		}
	})
	// An empty built-in or project group renders nothing, as the reference's
	// sections do; the user group always does, so its empty state can offer
	// the create action.
	if len(groups.builtin) > 0 {
		d.agentGroupCard(c, msg(c, "settings.agents.groupBuiltin", nil), groups.builtin)
	}
	if len(groups.project) > 0 {
		d.agentGroupCard(c, msg(c, "settings.agents.groupProject", nil), groups.project)
	}
	d.agentGroupCard(c, msg(c, "settings.agents.groupUser", nil), groups.user)
	if !tried {
		d.refreshAgents(server, workspace)
	}
}

// agentGroupCard renders one group's titled card. The user group's empty
// state carries the create action, as the reference's empty state does.
func (d *Desktop) agentGroupCard(c *ui.Context, title string, items []agentView) {
	t := c.Theme()
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
		ui.Text(c, title).Bold().FontSize(12).TextColor(t.TextMuted)
		ui.Text(c, itoa(len(items))).FontSize(12).TextColor(t.TextMuted)
	})
	clientui.SettingsListCard(c, func() {
		if len(items) == 0 {
			clientui.SettingsListRow(c, clientui.SettingsListRowOptions{}, func() {
				ui.Column(c).FillWidth().Gap(8).Children(func() {
					ui.Text(c, msg(c, "settings.agents.emptyUser", nil)).TextColor(t.TextMuted).FontSize(12)
					ui.Row(c).Children(func() {
						if ui.PrimaryButton(c, msg(c, "settings.agents.create", nil)).Clicked() {
							d.openAgentForm("")
						}
					})
				})
			})
			return
		}
		for i, agent := range items {
			agent := agent
			clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
				d.agentRow(c, agent)
			})
		}
	})
}

// agentRow renders one profile: the name with its badges, the description,
// and, for an editable user file, the enable switch and the edit and delete
// actions.
func (d *Desktop) agentRow(c *ui.Context, agent agentView) {
	t := c.Theme()
	server, _, ok := d.activeServer()
	workspace, hasWorkspace := "", false
	if ok {
		workspace, hasWorkspace = d.settingsWorkspaceString(server)
	}
	editable := agent.editable() && ok && hasWorkspace
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, agent.name).Grow(1).FontSize(clientui.SettingsIntroSize)
			if !agent.enabled {
				ui.Text(c, msg(c, "settings.providers.disabled", nil)).TextColor(t.TextMuted).FontSize(12)
			}
			if agent.source == "config" {
				ui.Text(c, msg(c, "settings.agents.sourceConfig", nil)).TextColor(t.TextMuted).FontSize(12)
			}
			if agent.model != "" {
				ui.Text(c, agent.model).TextColor(t.TextMuted).FontSize(12).SingleLine()
			}
			ui.Text(c, d.agentToolsLabel(c, agent)).TextColor(t.TextMuted).FontSize(12)
			if editable {
				enabled := agent.enabled
				ui.Switch(c, &enabled).Label(msg(c, "settings.agents.enable", nil))
				if enabled != agent.enabled {
					d.setAgentEnabled(workspace, agent, enabled)
				}
				if ui.Button(c, msg(c, "settings.agents.edit", nil)).Clicked() {
					d.openAgentForm(agent.id)
				}
				if ui.Button(c, msg(c, "common.delete", nil)).Clicked() {
					d.mu.Lock()
					d.agentDeleteOpen = true
					d.agentDeleteID = agent.id
					d.mu.Unlock()
				}
			}
		})
		if agent.description != "" {
			ui.Text(c, agent.description).TextColor(t.TextMuted).FontSize(12).Grow(1).SingleLine()
		}
	})
}

// agentToolsLabel is the row's tools summary: all of them, a count, or none.
func (d *Desktop) agentToolsLabel(c *ui.Context, agent agentView) string {
	if len(agent.tools) == 0 && len(agent.denyTools) == 0 {
		return msg(c, "settings.agents.toolsAll", nil)
	}
	if len(agent.tools) == 0 {
		return msg(c, "settings.agents.toolsNone", nil)
	}
	return msg(c, "settings.agents.toolsCount", map[string]any{"count": len(agent.tools)})
}

// openAgentForm opens the edit dialog: blank for a create, prefilled from the
// listing for an edit. It runs on the UI thread.
func (d *Desktop) openAgentForm(id string) {
	form := agentEditForm{}
	if id != "" {
		server, _, ok := d.activeServer()
		if ok {
			if workspace, has := d.settingsWorkspaceString(server); has {
				d.mu.Lock()
				for _, agent := range d.agentList[workspace] {
					if agent.id == id {
						form = agentEditForm{
							name:        agent.name,
							description: agent.description,
							mode:        agent.mode,
							model:       agent.model,
							prompt:      agent.prompt,
						}
						if len(agent.tools) > 0 {
							form.tools = strings.Join(agent.tools, ", ")
						}
						break
					}
				}
				d.mu.Unlock()
			}
		}
	}
	d.agentForm = form
	d.agentFormEdit = id
	d.agentFormOpen = true
	d.mu.Lock()
	d.agentFormErr = ""
	d.mu.Unlock()
}

// agentsDialogs renders the page's dialogs while the Agents page is showing.
// The create and edit views are in-page, like the reference's; only the
// delete confirmation is a dialog.
func (d *Desktop) agentsDialogs(c *ui.Context) {
	if d.settingsNav != settingsPage("agents") {
		return
	}
	d.agentDeleteDialog(c)
}

// agentFormPage is the create and edit view, replacing the listing in place
// as the reference's form view does: a breadcrumb back to the list, the
// title with its one-line hint, and the profile's fields. The server
// revalidates everything; the local checks keep an invalid draft from
// leaving.
func (d *Desktop) agentFormPage(c *ui.Context) {
	t := c.Theme()
	d.mu.Lock()
	busy := d.agentFormBusy
	err := d.agentFormErr
	d.mu.Unlock()
	editing := d.agentFormEdit
	title := msg(c, "settings.agents.newTitle", nil)
	hintKey := "settings.agents.addHint"
	if editing != "" {
		title = msg(c, "settings.agents.editTitle", nil)
		hintKey = "settings.agents.editHint"
	}
	// The breadcrumb carries the list back: the section crumb is the
	// clickable parent, the draft's name the current page.
	name := strings.TrimSpace(d.agentForm.name)
	crumbs := []clientui.SettingsCrumb{
		{Label: msg(c, "settings.cat.agents", nil), OnPress: func() { d.agentFormOpen = false }},
		{Label: title},
	}
	if editing != "" && name != "" {
		crumbs[1].Label = name
	}
	clientui.SettingsBreadcrumb(c, crumbs)

	ui.Column(c).FillWidth().Gap(clientui.SettingsTitleToIntro).Children(func() {
		clientui.SettingsTitle(c, title)
		clientui.SettingsIntro(c, msg(c, hintKey, nil))
	})
	ui.Column(c).FillWidth().Gap(8).Children(func() {
		clientui.SettingsField(c, msg(c, "settings.agents.fieldName", nil), func() {
			ui.TextInput(c.Key("agent-name"), &d.agentForm.name).
				Label(msg(c, "settings.agents.fieldName", nil)).
				Placeholder(msg(c, "settings.agents.namePlaceholder", nil)).FillWidth()
		})
		clientui.SettingsField(c, msg(c, "settings.agents.fieldDescription", nil), func() {
			ui.TextInput(c.Key("agent-description"), &d.agentForm.description).
				Label(msg(c, "settings.agents.fieldDescription", nil)).FillWidth()
		})
		ui.Row(c).FillWidth().Gap(8).Children(func() {
			clientui.SettingsField(c, msg(c, "settings.agents.fieldMode", nil), func() {
				clientui.SettingsSelect(c, "agent-mode", &d.agentSelectOpen,
					200, d.agentForm.mode, d.agentModeItems(c), func(choice string) {
						d.agentForm.mode = choice
					})
			})
			clientui.SettingsField(c, msg(c, "settings.agents.fieldModel", nil), func() {
				ui.TextInput(c.Key("agent-model"), &d.agentForm.model).
					Label(msg(c, "settings.agents.fieldModel", nil)).FillWidth()
			})
		})
		clientui.SettingsField(c, msg(c, "settings.agents.fieldTools", nil), func() {
			ui.TextInput(c.Key("agent-tools"), &d.agentForm.tools).
				Label(msg(c, "settings.agents.fieldTools", nil)).
				Placeholder(msg(c, "settings.agents.toolsPlaceholder", nil)).FillWidth()
		})
		clientui.SettingsField(c, msg(c, "settings.agents.fieldPrompt", nil), func() {
			prompt := ui.TextAreaBase(c.Key("agent-prompt"), &d.agentForm.prompt).
				Height(200).FillWidth().Radius(8).
				BorderWidth(1).BorderColor(t.Border).Background(t.Background).
				FontSize(clientui.SettingsIntroSize).
				Label(msg(c, "settings.agents.fieldPrompt", nil))
			if d.agentForm.tried && strings.TrimSpace(d.agentForm.prompt) == "" {
				prompt.BorderColor(t.Danger)
			}
		})
		if err != "" {
			settingsError(c, err)
		}
		ui.Row(c).FillWidth().Gap(clientui.Space8).Children(func() {
			if editing != "" {
				deleting := ui.Button(c, msg(c, "common.delete", nil))
				deleting.TextColor(t.Danger)
				if deleting.Clicked() {
					d.mu.Lock()
					d.agentDeleteOpen = true
					d.agentDeleteID = editing
					d.mu.Unlock()
				}
			}
			ui.Spacer(c)
			if ui.PrimaryButton(c, msg(c, "common.save", nil)).
				Disabled(busy || !d.agentForm.valid()).Clicked() {
				d.agentForm.tried = true
				if server, _, ok := d.activeServer(); ok {
					if workspace, has := d.settingsWorkspaceString(server); has {
						d.submitAgentForm(server, workspace, editing)
					}
				}
			}
			if ui.Button(c, msg(c, "common.cancel", nil)).Clicked() {
				d.agentFormOpen = false
			}
		})
	})
}

// agentModeItems is the mode select's three entries.
func (d *Desktop) agentModeItems(c *ui.Context) []clientui.SettingsSelectItem {
	return []clientui.SettingsSelectItem{
		{Value: "", Label: msg(c, "settings.agents.modeAll", nil)},
		{Value: "primary", Label: msg(c, "settings.agents.modePrimary", nil)},
		{Value: "subagent", Label: msg(c, "settings.agents.modeSubagent", nil)},
	}
}

// agentDeleteDialog confirms the delete: the profile's file goes away, and
// the sessions can no longer select it.
func (d *Desktop) agentDeleteDialog(c *ui.Context) {
	if !d.agentDeleteOpen {
		return
	}
	t := c.Theme()
	name := d.agentDeleteID
	d.mu.Lock()
	busy := d.agentDeleteBusy
	d.mu.Unlock()
	panel, _ := clientui.Modal(c, "agents-delete", &d.agentDeleteOpen, func() {
		settingsDialogFrame(c, 420, func() {
			ui.Text(c, msg(c, "settings.agents.deleteTitle", map[string]any{"name": name})).
				Bold().FontSize(clientui.SettingsTitleSize - 6)
			ui.Text(c, msg(c, "settings.agents.deleteBody", nil)).
				FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted).LineHeight(24.0 / 14.0)
			if busy {
				ui.Text(c, msg(c, "settings.agents.deleting", nil)).TextColor(t.TextMuted).FontSize(12)
			}
			ui.Row(c).Gap(clientui.Space8).Children(func() {
				deleting := ui.PrimaryButton(c, msg(c, "common.delete", nil)).Disabled(busy)
				deleting.TextColor(t.Danger)
				if deleting.Clicked() {
					if server, _, ok := d.activeServer(); ok {
						if workspace, has := d.settingsWorkspaceString(server); has {
							d.submitAgentDelete(server, workspace, name)
						}
					}
				}
				if ui.Button(c, msg(c, "common.cancel", nil)).AutoFocus().Clicked() {
					d.agentDeleteOpen = false
				}
				ui.Spacer(c)
			})
		})
	})
	panel.Width(420).Label(msg(c, "settings.agents.deleteTitle", map[string]any{"name": name}))
}

// refreshAgents fetches the workspace's resolved profiles once, the tried-map
// discipline the data pages share: the mark goes on before the fetch leaves,
// and an error takes it off so a later build retries.
func (d *Desktop) refreshAgents(server *clientcore.ServerCore, workspace string) {
	d.mu.Lock()
	if d.agentTried == nil {
		d.agentTried = map[string]bool{}
	}
	d.agentTried[workspace] = true
	d.mu.Unlock()
	go func() {
		list, err := server.Connection().AgentDefinitions(context.Background(), workspace)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.agentErr = err.Error()
				delete(d.agentTried, workspace)
				d.mu.Unlock()
				return
			}
			d.agentErr = ""
			// The wire entry is copied field by field, unnamed: the shell
			// reaches the wire through clientcore only.
			views := make([]agentView, 0, len(list.Items))
			for _, item := range list.Items {
				view := agentView{
					id:          item.ID,
					name:        item.Name,
					description: item.Description,
					model:       item.Model.Or(""),
					mode:        string(item.Mode.Or("")),
					prompt:      item.Prompt,
					builtin:     item.Builtin,
					scope:       string(item.Scope),
					source:      string(item.Source),
					path:        item.Path.Or(""),
					enabled:     item.Enabled,
				}
				if len(item.Tools) > 0 {
					view.tools = append([]string(nil), item.Tools...)
				}
				if len(item.DenyTools) > 0 {
					view.denyTools = append([]string(nil), item.DenyTools...)
				}
				views = append(views, view)
			}
			if d.agentList == nil {
				d.agentList = map[string][]agentView{}
			}
			d.agentList[workspace] = views
			d.mu.Unlock()
		})
	}()
}

// setAgentEnabled flips one profile's enabled state at once, so the switch
// never rebounds, and lets the refetch carry the server's truth.
func (d *Desktop) setAgentEnabled(workspace string, agent agentView, enabled bool) {
	d.mu.Lock()
	for i, listed := range d.agentList[workspace] {
		if listed.id == agent.id {
			d.agentList[workspace][i].enabled = enabled
			break
		}
	}
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	go func() {
		_, err := server.Connection().SetAgentEnabled(context.Background(), workspace, agent.id, enabled)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.agentErr = err.Error()
			}
			delete(d.agentTried, workspace)
			d.mu.Unlock()
		})
	}()
}

// submitAgentForm creates or updates the profile. It runs off the UI thread.
func (d *Desktop) submitAgentForm(server *clientcore.ServerCore, workspace, editing string) {
	d.mu.Lock()
	busy := d.agentFormBusy
	d.mu.Unlock()
	if busy {
		return
	}
	input := clientkit.AgentInput{
		Name:        strings.TrimSpace(d.agentForm.name),
		Description: strings.TrimSpace(d.agentForm.description),
		Mode:        d.agentForm.mode,
		Model:       strings.TrimSpace(d.agentForm.model),
		Prompt:      strings.TrimSpace(d.agentForm.prompt),
	}
	if tools := strings.TrimSpace(d.agentForm.tools); tools != "" {
		input.Tools = []string{}
		for _, tool := range strings.Split(tools, ",") {
			if tool = strings.TrimSpace(tool); tool != "" {
				input.Tools = append(input.Tools, tool)
			}
		}
		if len(input.Tools) == 0 {
			input.Tools = nil
		}
	}
	d.mu.Lock()
	d.agentFormBusy = true
	d.agentFormErr = ""
	d.mu.Unlock()
	go func() {
		var err error
		if editing != "" {
			_, err = server.Connection().UpdateAgentDefinition(context.Background(), workspace, editing, input)
		} else {
			_, err = server.Connection().CreateAgentDefinition(context.Background(), workspace, input)
		}
		d.onMain(func() {
			d.mu.Lock()
			d.agentFormBusy = false
			if err != nil {
				d.agentFormErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.agentFormOpen = false
			delete(d.agentTried, workspace)
			d.mu.Unlock()
		})
	}()
}

// submitAgentDelete deletes the profile's file. It runs off the UI thread.
func (d *Desktop) submitAgentDelete(server *clientcore.ServerCore, workspace, id string) {
	d.mu.Lock()
	busy := d.agentDeleteBusy
	d.mu.Unlock()
	if busy {
		return
	}
	d.mu.Lock()
	d.agentDeleteBusy = true
	d.mu.Unlock()
	go func() {
		err := server.Connection().DeleteAgentDefinition(context.Background(), workspace, id)
		d.onMain(func() {
			d.mu.Lock()
			d.agentDeleteBusy = false
			if err != nil {
				d.agentErr = err.Error()
				d.mu.Unlock()
				return
			}
			// A delete from the form view closes it too: the profile is gone.
			d.agentDeleteOpen = false
			d.agentDeleteID = ""
			d.agentFormOpen = false
			d.agentFormEdit = ""
			delete(d.agentTried, workspace)
			d.mu.Unlock()
		})
	}()
}
