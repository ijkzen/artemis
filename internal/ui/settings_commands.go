// The Commands settings page: the workspace's command definitions in one
// installed group, with the reference's scope switch, search, and header
// actions. A Markdown definition file row opens the edit form — the create
// and edit views replace the listing in place, a breadcrumb back to the list,
// never a dialog — toggles through the global config's disabled list, and
// deletes with a confirmation. The built-in commands stay off the page: the
// composer's slash menu lists them.

package ui

import (
	"context"
	"regexp"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// commandView is one resolved command's listing state, the wire entry the
// page filters by scope and search and renders.
type commandView struct {
	id           string
	description  string
	argumentHint string
	prompt       string
	scope        string
	source       string
	path         string
	enabled      bool
}

// editable reports whether the command is a Markdown definition file the page
// may open, save, or delete. A JSON or JSONC file and an inline configuration
// command toggle but never rewrite.
func (v commandView) editable() bool {
	return v.source == "file" && strings.HasSuffix(strings.ToLower(v.path), ".md")
}

// commandNamePattern is the name the server accepts, checked locally so an
// invalid draft never leaves the page.
var commandNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// commandEditForm is the form's fields, owned by the UI thread.
type commandEditForm struct {
	name         string
	description  string
	argumentHint string
	prompt       string
	scope        string
	tried        bool
}

// valid reports whether the draft may leave the form, by the server's rules:
// a non-empty prompt, plus — on a create only — the reference's name pattern,
// one to fifty characters. An edit pins the name to the file being replaced,
// so its nested IDs never trip the pattern.
func (f commandEditForm) valid(editing bool) bool {
	if strings.TrimSpace(f.prompt) == "" {
		return false
	}
	if editing {
		return true
	}
	name := strings.TrimSpace(f.name)
	return len(name) >= 1 && len(name) <= 50 && commandNamePattern.MatchString(name)
}

// commandsSettings is the Commands page. The create and edit views replace
// the listing in place, as the reference's form view does.
func (d *Desktop) commandsSettings(c *ui.Context) {
	if d.commandFormOpen {
		d.commandFormPage(c)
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
	if d.commandScope == "" {
		d.commandScope = "user"
	}
	listKey := d.defListKey(workspace, "commands")
	d.mu.Lock()
	list := d.commandList[listKey]
	err := d.commandErr
	scope := d.commandScope
	search := strings.ToLower(strings.TrimSpace(d.commandSearch))
	d.mu.Unlock()
	if err != "" {
		settingsError(c, err)
	}

	filtered := make([]commandView, 0, len(list))
	for _, command := range list {
		if scope == "user" && command.scope != "global" {
			continue
		}
		if scope == "project" && command.scope != "project" {
			continue
		}
		if search != "" &&
			!strings.Contains(strings.ToLower(command.id), search) &&
			!strings.Contains(strings.ToLower(command.description), search) &&
			!strings.Contains(strings.ToLower(command.argumentHint), search) &&
			!strings.Contains(strings.ToLower(command.prompt), search) {
			continue
		}
		filtered = append(filtered, command)
	}

	// The header row: the scope select, the filtered count, and the search
	// field, as the reference's header does.
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
		clientui.SettingsSelect(c, "command-scope", &d.commandSelectOpen, 200,
			d.commandScopeLabel(c, scope), d.commandScopeItems(c), func(choice string) {
				d.mu.Lock()
				d.commandScope = choice
				d.mu.Unlock()
			})
		d.projectRootSelector(c, server, workspace, "commands")
		ui.Text(c, msg(c, "settings.commands.count", map[string]any{"count": len(filtered)})).
			FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted)
		ui.Spacer(c)
		clientui.SearchField(c, clientui.SearchFieldOptions{
			Key:         "command-search",
			Query:       &d.commandSearch,
			Label:       msg(c, "settings.commands.searchPlaceholder", nil),
			Placeholder: msg(c, "settings.commands.searchPlaceholder", nil),
		}).Width(256)
	})

	switch {
	case search != "" && len(filtered) == 0:
		d.commandDashedCard(c, func() {
			ui.Text(c, msg(c, "settings.commands.searchEmpty", nil)).
				FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted)
		})
	case len(filtered) == 0:
		// The empty state offers the create action, as the reference's does.
		d.commandDashedCard(c, func() {
			ui.Column(c).AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
				ui.Text(c, msg(c, "settings.commands.emptyTitle", nil)).Bold().
					FontSize(clientui.SettingsIntroSize)
				ui.Text(c, msg(c, "settings.commands.emptyDescription", nil)).
					FontSize(12).TextColor(t.TextMuted)
				emptyNewCommand := ui.PrimaryButton(c, msg(c, "settings.commands.new", nil))
				if emptyNewCommand.Clicked() {
					d.openCommandForm("")
				}
				d.jumpScroll(emptyNewCommand, "commands.new")
			})
		})
	default:
		// The group header carries the refresh and create actions, as the
		// reference's installed header does.
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
			ui.Text(c, msg(c, "settings.commands.installedTitle", nil)).Bold().
				FontSize(clientui.SettingsIntroSize)
			ui.Text(c, itoa(len(filtered))).FontSize(12).TextColor(t.TextMuted)
			ui.Spacer(c)
			refresh := ui.ButtonBase(c.Key("commands-refresh")).
				Width(clientui.IconControlSize).Height(clientui.IconControlSize).Radius(6).Center().
				Label(msg(c, "settings.commands.refresh", nil))
			refresh.Children(func() { ui.Icon(c, icons.RefreshCw).FontSize(14).TextColor(t.TextMuted) })
			if refresh.Clicked() {
				d.mu.Lock()
				clientcore.ResetFetchGate(&d.commandTried, listKey)
				d.mu.Unlock()
			}
			newCommand := ui.PrimaryButton(c, msg(c, "settings.commands.new", nil))
			if newCommand.Clicked() {
				d.openCommandForm("")
			}
			d.jumpScroll(newCommand, "commands.new")
		})
		clientui.SettingsListCard(c, func() {
			for i, command := range filtered {
				command := command
				clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
					d.commandRow(c, workspace, command)
				})
			}
		})
	}
	d.refreshCommandDefinitions(server, workspace)
}

// commandScopeLabel names a scope choice the way the scope select shows it.
func (d *Desktop) commandScopeLabel(c *ui.Context, scope string) string {
	if scope == "project" {
		return msg(c, "settings.commands.scopeProject", nil)
	}
	return msg(c, "settings.commands.scopeUser", nil)
}

// commandScopeItems is the scope select's two entries.
func (d *Desktop) commandScopeItems(c *ui.Context) []clientui.SettingsSelectItem {
	return []clientui.SettingsSelectItem{
		{Value: "user", Label: msg(c, "settings.commands.scopeUser", nil)},
		{Value: "project", Label: msg(c, "settings.commands.scopeProject", nil)},
	}
}

// commandDashedCard renders one dashed empty-state card, the reference's
// rounded-xl border-dashed box: centered content on 40px vertical padding.
func (d *Desktop) commandDashedCard(c *ui.Context, build func()) {
	t := c.Theme()
	ui.Column(c).FillWidth().AlignItems(ui.Center).
		Padding(40, 16, 40, 16).Gap(clientui.Space12).
		BorderStyle(ui.BorderDashed).BorderWidth(1).BorderColor(t.Border).
		Radius(clientui.SettingsCardRadius).Children(func() {
		build()
	})
}

// commandRow renders one command: the terminal tile, the name with its
// argument hint, the description, the enable switch, and, for a Markdown
// file, the whole text block opens the edit form.
func (d *Desktop) commandRow(c *ui.Context, workspace string, command commandView) {
	t := c.Theme()
	openForm := command.editable()
	clientui.SettingsListHoverRow(c, openForm, func() bool {
		// The 36x36 rounded tile carries the command's terminal glyph, as the
		// reference's icon cell does.
		ui.Box(c).Width(36).Height(36).Radius(clientui.SettingsCardRadius).
			AlignItems(ui.Center).Justify(ui.Center).Background(t.Background).
			Children(func() {
				ui.Icon(c, icons.TerminalCommand).FontSize(16).TextColor(t.TextMuted)
			})
		click := ui.ButtonBase(c.Key("command-open-" + command.id)).Grow(1).
			Justify(ui.Start).AlignItems(ui.Center).Radius(8)
		click.Children(func() {
			ui.Column(c).Gap(2).Children(func() {
				ui.Row(c).Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "/"+command.id).Bold().FontSize(clientui.SettingsIntroSize).SingleLine()
					if command.argumentHint != "" {
						ui.Text(c, command.argumentHint).FontSize(clientui.SettingsIntroSize).
							TextColor(clientui.TextSubtlest(t)).SingleLine()
					}
				})
				description := command.description
				if description == "" {
					description = msg(c, "settings.commands.noDescription", nil)
				}
				ui.Text(c, description).FontSize(12).TextColor(t.TextMuted).SingleLine()
			})
		})
		if openForm && click.Clicked() {
			d.openCommandForm(command.id)
		}
		enabled := command.enabled
		clientui.Switch(c, &enabled).Label(msg(c, "settings.commands.enable", nil))
		if enabled != command.enabled {
			d.setCommandEnabled(workspace, command, enabled)
		}
		return openForm && click.Pressed()
	})
}

// openCommandForm opens the create and edit view: blank for a create, scope
// defaulting to the listing's, prefilled from the listing for an edit. It
// runs on the UI thread.
func (d *Desktop) openCommandForm(id string) {
	form := commandEditForm{}
	if d.commandScope == "project" {
		form.scope = "project"
	} else {
		form.scope = "user"
	}
	if id != "" {
		server, _, ok := d.activeServer()
		if ok {
			if workspace, has := d.settingsWorkspaceString(server); has {
				listKey := d.defListKey(workspace, "commands")
				d.mu.Lock()
				for _, command := range d.commandList[listKey] {
					if command.id == id {
						form = commandEditForm{
							name:         command.id,
							description:  command.description,
							argumentHint: command.argumentHint,
							prompt:       command.prompt,
							scope:        command.scope,
						}
						break
					}
				}
				d.mu.Unlock()
			}
		}
	}
	d.commandForm = form
	d.commandFormEdit = id
	d.commandFormOpen = true
	d.mu.Lock()
	d.commandFormErr = ""
	d.mu.Unlock()
}

// commandsDialogs renders the page's dialogs while the Commands page is
// showing. The create and edit views are in-page, like the reference's; only
// the delete confirmation is a dialog.
func (d *Desktop) commandsDialogs(c *ui.Context) {
	if d.settingsNav != settingsPage("commands") {
		return
	}
	d.commandDeleteDialog(c)
}

// commandFormPage is the create and edit view, replacing the listing in place
// as the reference's form view does: a breadcrumb back to the list, the title
// with its one-line hint, and the command's fields. The server revalidates
// everything; the local checks keep an invalid draft from leaving.
func (d *Desktop) commandFormPage(c *ui.Context) {
	t := c.Theme()
	d.mu.Lock()
	busy := d.commandFormBusy
	err := d.commandFormErr
	d.mu.Unlock()
	editing := d.commandFormEdit
	title := msg(c, "settings.commands.addNew", nil)
	hintKey := "settings.commands.addHint"
	if editing != "" {
		title = msg(c, "settings.commands.edit", nil)
		hintKey = "settings.commands.editHint"
	}
	// The breadcrumb carries the list back: the section crumb is the
	// clickable parent, the command's name the current page.
	name := strings.TrimSpace(d.commandForm.name)
	crumbs := []clientui.SettingsCrumb{
		{Label: msg(c, "settings.cat.commands", nil), OnPress: func() { d.commandFormOpen = false }},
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
	ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
		// The name leads and the scope trails, as the reference's first row
		// does; both lock on an edit — the name stays the file's, the scope
		// stays where the file lives.
		ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Start).Children(func() {
			ui.Column(c).Width(192).Gap(clientui.Space8).Children(func() {
				nameInput := ui.TextInput(c.Key("command-name"), &d.commandForm.name).
					Label(msg(c, "settings.commands.fieldName", nil)).
					Placeholder(msg(c, "settings.commands.namePlaceholder", nil)).
					Disabled(editing != "").FillWidth()
				if editing == "" && d.commandForm.tried && !commandNamePattern.MatchString(strings.TrimSpace(d.commandForm.name)) {
					nameInput.BorderColor(t.Danger)
				}
			})
			ui.Spacer(c)
			ui.Column(c).Gap(clientui.Space8).Children(func() {
				ui.Text(c, msg(c, "settings.commands.fieldScope", nil)).FontSize(12).TextColor(t.TextMuted)
				if editing != "" {
					ui.Box(c).Width(200).Height(clientui.ControlHeight).
						Radius(clientui.SettingsSelectRadius).Padding(0, clientui.Space12).
						BorderWidth(1).BorderColor(t.Border).Background(clientui.InputSurface(t)).
						AlignItems(ui.Center).Justify(ui.Start).Children(func() {
						ui.Text(c, d.commandScopeLabel(c, d.commandForm.scope)).
							FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted)
					})
					return
				}
				clientui.SettingsSelect(c, "command-form-scope", &d.commandFormSelectOpen, 200,
					d.commandScopeLabel(c, d.commandForm.scope), d.commandScopeItems(c), func(choice string) {
						d.commandForm.scope = choice
					})
			})
		})
		if editing == "" && d.commandForm.tried && !commandNamePattern.MatchString(strings.TrimSpace(d.commandForm.name)) {
			if strings.TrimSpace(d.commandForm.name) == "" {
				ui.Text(c, msg(c, "settings.commands.nameRequired", nil)).FontSize(12).TextColor(t.Danger)
			} else {
				ui.Text(c, msg(c, "settings.commands.nameCharacters", nil)).FontSize(12).TextColor(t.Danger)
			}
		}
		clientui.SettingsField(c, msg(c, "settings.commands.fieldDescription", nil), func() {
			ui.TextInput(c.Key("command-description"), &d.commandForm.description).
				Label(msg(c, "settings.commands.fieldDescription", nil)).
				Placeholder(msg(c, "settings.commands.descriptionPlaceholder", nil)).FillWidth()
		})
		clientui.SettingsField(c, msg(c, "settings.commands.fieldArgumentHint", nil), func() {
			ui.TextInput(c.Key("command-argument-hint"), &d.commandForm.argumentHint).
				Label(msg(c, "settings.commands.fieldArgumentHint", nil)).
				Placeholder(msg(c, "settings.commands.argumentHintPlaceholder", nil)).FillWidth()
		})
		clientui.SettingsField(c, msg(c, "settings.commands.fieldPrompt", nil), func() {
			prompt := ui.TextAreaBase(c.Key("command-prompt"), &d.commandForm.prompt).
				Height(112).FillWidth().Radius(8).
				BorderWidth(1).BorderColor(t.Border).Background(t.Background).
				FontSize(clientui.SettingsIntroSize).
				Label(msg(c, "settings.commands.fieldPrompt", nil))
			if d.commandForm.tried && strings.TrimSpace(d.commandForm.prompt) == "" {
				prompt.BorderColor(t.Danger)
			}
		})
		if d.commandForm.tried && strings.TrimSpace(d.commandForm.prompt) == "" {
			ui.Text(c, msg(c, "settings.commands.promptRequired", nil)).FontSize(12).TextColor(t.Danger)
		}
		if err != "" {
			settingsError(c, err)
		}
		ui.Row(c).FillWidth().Gap(clientui.Space8).Children(func() {
			if editing != "" {
				deleting := ui.Button(c, msg(c, "common.delete", nil))
				deleting.TextColor(t.Danger)
				if deleting.Clicked() {
					d.mu.Lock()
					d.commandDeleteOpen = true
					d.commandDeleteID = editing
					d.mu.Unlock()
				}
			}
			ui.Spacer(c)
			if ui.PrimaryButton(c, msg(c, "common.save", nil)).
				Disabled(busy || !d.commandForm.valid(editing != "")).Clicked() {
				d.commandForm.tried = true
				if server, _, ok := d.activeServer(); ok {
					if workspace, has := d.settingsWorkspaceString(server); has {
						d.submitCommandForm(server, workspace, editing)
					}
				}
			}
			if ui.Button(c, msg(c, "common.cancel", nil)).Clicked() {
				d.commandFormOpen = false
			}
		})
	})
}

// commandDeleteDialog confirms the delete: the command's file goes away, and
// the composer's slash token stops expanding.
func (d *Desktop) commandDeleteDialog(c *ui.Context) {
	d.mu.Lock()
	open := d.commandDeleteOpen
	busy := d.commandDeleteBusy
	d.mu.Unlock()
	if !open {
		return
	}
	t := c.Theme()
	name := d.commandDeleteID
	panel, dismissed := clientui.Modal(c, "commands-delete", open, func() {
		settingsDialogFrame(c, func() {
			ui.Text(c, msg(c, "settings.commands.deleteTitle", nil)).
				Bold().FontSize(clientui.SettingsTitleSize - 6)
			ui.Text(c, msg(c, "settings.commands.deleteBody", map[string]any{"name": "/" + name})).
				FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted).LineHeight(24.0 / 14.0)
			if busy {
				ui.Text(c, msg(c, "settings.commands.deleting", nil)).TextColor(t.TextMuted).FontSize(12)
			}
			ui.Row(c).Gap(clientui.Space8).Children(func() {
				deleting := ui.PrimaryButton(c, msg(c, "common.delete", nil)).Disabled(busy)
				deleting.TextColor(t.Danger)
				if deleting.Clicked() {
					if server, _, ok := d.activeServer(); ok {
						if workspace, has := d.settingsWorkspaceString(server); has {
							d.submitCommandDelete(server, workspace, name)
						}
					}
				}
				if ui.Button(c, msg(c, "common.cancel", nil)).AutoFocus().Clicked() {
					d.mu.Lock()
					d.commandDeleteOpen = false
					d.mu.Unlock()
				}
				ui.Spacer(c)
			})
		})
	})
	if dismissed {
		d.mu.Lock()
		d.commandDeleteOpen = false
		d.mu.Unlock()
	}
	panel.Width(420).Label(msg(c, "settings.commands.deleteTitle", nil))
}

// refreshCommands fetches the workspace's resolved definitions once, the
// tried-map discipline the data pages share: the mark goes on before the
// fetch leaves, and an error takes it off so a later build retries.
func (d *Desktop) refreshCommandDefinitions(server *clientcore.ServerCore, workspace string) {
	listKey := d.defListKey(workspace, "commands")
	d.mu.Lock()
	tok, start := clientcore.BeginFetchGate(&d.commandTried, listKey, server.ConfigStamp())
	d.mu.Unlock()
	if !start {
		return
	}
	go func() {
		list, err := server.Connection().CommandDefinitions(context.Background(), workspace, d.defRootArgs(workspace, "commands")...)
		d.onMain(func() {
			d.mu.Lock()
			if !clientcore.DoneFetchGate(&d.commandTried, listKey, tok) {
				d.mu.Unlock()
				return
			}
			if err != nil {
				d.commandErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.commandErr = ""
			// The wire entry is copied field by field, unnamed: the shell
			// reaches the wire through clientcore only.
			views := make([]commandView, 0, len(list.Items))
			for _, item := range list.Items {
				views = append(views, commandView{
					id:           item.ID,
					description:  item.Description.Or(""),
					argumentHint: item.ArgumentHint.Or(""),
					prompt:       item.Prompt,
					scope:        string(item.Scope),
					source:       string(item.Source),
					path:         item.Path.Or(""),
					enabled:      item.Enabled,
				})
			}
			if d.commandList == nil {
				d.commandList = map[string][]commandView{}
			}
			d.commandList[listKey] = views
			d.mu.Unlock()
		})
	}()
}

// setCommandEnabled flips one command's enabled state at once, so the switch
// never rebounds, and lets the refetch carry the server's truth.
func (d *Desktop) setCommandEnabled(workspace string, command commandView, enabled bool) {
	listKey := d.defListKey(workspace, "commands")
	d.mu.Lock()
	for i, listed := range d.commandList[listKey] {
		if listed.id == command.id {
			d.commandList[listKey][i].enabled = enabled
			break
		}
	}
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	go func() {
		_, err := server.Connection().SetCommandEnabled(context.Background(), workspace, command.id, enabled, d.defRootArgs(workspace, "commands")...)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.commandErr = err.Error()
			}
			clientcore.ResetFetchGate(&d.commandTried, listKey)
			d.mu.Unlock()
			if err == nil {
				d.invalidateSlashCatalog(workspace)
			}
		})
	}()
}

// submitCommandForm creates or updates the command. It runs off the UI
// thread.
func (d *Desktop) submitCommandForm(server *clientcore.ServerCore, workspace, editing string) {
	listKey := d.defListKey(workspace, "commands")
	d.mu.Lock()
	busy := d.commandFormBusy
	d.mu.Unlock()
	if busy {
		return
	}
	input := clientkit.CommandInput{
		Name:         strings.TrimSpace(d.commandForm.name),
		Description:  strings.TrimSpace(d.commandForm.description),
		ArgumentHint: strings.TrimSpace(d.commandForm.argumentHint),
		Prompt:       strings.TrimSpace(d.commandForm.prompt),
		Scope:        d.commandForm.scope,
	}
	if editing == "" && d.defExtraRoot(workspace, "commands") {
		input.Scope = "project"
	}
	d.mu.Lock()
	d.commandFormBusy = true
	d.commandFormErr = ""
	d.mu.Unlock()
	go func() {
		var err error
		if editing != "" {
			_, err = server.Connection().UpdateCommandDefinition(context.Background(), workspace, editing, input, d.defRootArgs(workspace, "commands")...)
		} else {
			_, err = server.Connection().CreateCommandDefinition(context.Background(), workspace, input, d.defRootArgs(workspace, "commands")...)
		}
		d.onMain(func() {
			d.mu.Lock()
			d.commandFormBusy = false
			if err != nil {
				d.commandFormErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.commandFormOpen = false
			d.commandFormEdit = ""
			clientcore.ResetFetchGate(&d.commandTried, listKey)
			d.mu.Unlock()
			if err == nil {
				d.invalidateSlashCatalog(workspace)
			}
		})
	}()
}

// submitCommandDelete deletes the command's file. It runs off the UI thread.
func (d *Desktop) submitCommandDelete(server *clientcore.ServerCore, workspace, id string) {
	listKey := d.defListKey(workspace, "commands")
	d.mu.Lock()
	busy := d.commandDeleteBusy
	d.mu.Unlock()
	if busy {
		return
	}
	d.mu.Lock()
	d.commandDeleteBusy = true
	d.mu.Unlock()
	go func() {
		err := server.Connection().DeleteCommandDefinition(context.Background(), workspace, id, d.defRootArgs(workspace, "commands")...)
		d.onMain(func() {
			d.mu.Lock()
			d.commandDeleteBusy = false
			if err != nil {
				d.commandErr = err.Error()
				d.mu.Unlock()
				return
			}
			// A delete from the form view closes it too: the command is gone.
			d.commandDeleteOpen = false
			d.commandDeleteID = ""
			d.commandFormOpen = false
			d.commandFormEdit = ""
			clientcore.ResetFetchGate(&d.commandTried, listKey)
			d.mu.Unlock()
			if err == nil {
				d.invalidateSlashCatalog(workspace)
			}
		})
	}()
}
