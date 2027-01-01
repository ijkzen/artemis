package mobileui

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

// The Commands page: the workspace's command definitions as rows, one scope
// at a time behind the scope select, and the create and edit views that
// replace the listing in place. A Markdown file's row opens the edit form;
// a JSON or JSONC file and an inline configuration command toggle but never
// rewrite. The built-in commands stay in the composer's menu.

// mobileCommandView is one command for the page.
type mobileCommandView struct {
	id           string
	description  string
	argumentHint string
	prompt       string
	scope        string
	source       string
	path         string
	enabled      bool
}

// editable reports whether the command is a Markdown definition file the
// page may open, save, or delete.
func (v mobileCommandView) editable() bool {
	return v.source == "file" && strings.HasSuffix(strings.ToLower(v.path), ".md")
}

// commandNamePattern is the name the server accepts, checked locally so an
// invalid draft never leaves the page.
var commandNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// mobileCommandEditForm is the form's fields, owned by the UI thread.
type mobileCommandEditForm struct {
	name         string
	description  string
	argumentHint string
	prompt       string
	scope        string
	tried        bool
}

// valid reports whether the draft may leave the form, by the server's rules:
// a non-empty prompt, plus — on a create only — the reference's name
// pattern, one to fifty characters. An edit pins the name to the file being
// replaced, so its nested IDs never trip the pattern.
func (f mobileCommandEditForm) valid(editing bool) bool {
	if strings.TrimSpace(f.prompt) == "" {
		return false
	}
	if editing {
		return true
	}
	name := strings.TrimSpace(f.name)
	return len(name) >= 1 && len(name) <= 50 && commandNamePattern.MatchString(name)
}

// commandsSettingsPage is the Commands category's page.
func (m *Mobile) commandsListView(c *ui.Context) {
	t := c.Theme()
	server, _, ok := m.activeServer()
	if !ok {
		ui.Column(c.Key("settings-commands")).Fill().Background(t.Background).Children(func() {
			m.settingsPageBar(c, "commands", nil)
			m.settingsNotePage(c, "commands", "settings.servers.none")
		})
		return
	}
	workspace, hasWorkspace := m.settingsWorkspace(server)
	listKey := m.mobileDefListKey(workspace, "commands")
	if !hasWorkspace {
		ui.Column(c.Key("settings-commands")).Fill().Background(t.Background).Children(func() {
			m.settingsPageBar(c, "commands", nil)
			m.settingsNotePage(c, "commands", "settings.servers.none")
		})
		return
	}
	if m.commandScope == "" {
		m.commandScope = "user"
	}
	m.mu.Lock()
	list := m.commandList[listKey]
	commandsErr := m.commandErr
	scope := m.commandScope
	m.mu.Unlock()
	if commandsErr != "" {
		ui.Text(c, commandsErr).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
	}
	search := strings.ToLower(strings.TrimSpace(m.commandSearch))
	filtered := make([]mobileCommandView, 0, len(list))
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
	newLabel := msg(c, "settings.commands.new", nil)
	refreshLabel := msg(c, "settings.commands.refresh", nil)
	ui.Column(c.Key("settings-commands")).Fill().Background(t.Background).Children(func() {
		m.settingsPageBar(c, "commands", func() {
			if clientui.QuietIcon(c, "commands-refresh", refreshLabel, refreshLabel, icons.RefreshCw,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.mu.Lock()
				clientcore.ResetFetchGate(&m.commandTried, listKey)
				m.mu.Unlock()
			}
			if clientui.QuietIcon(c, "commands-new", newLabel, newLabel, icons.Plus,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.openCommandForm("")
			}
		})
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.settingsIntro(c, "commands")
				clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
					Key: "command-scope", Open: &m.commandSelectOpen,
					Value: m.commandScopeLabel(c, scope),
					Items: m.commandScopeItems(c),
					OnPick: func(choice string) {
						m.mu.Lock()
						m.commandScope = choice
						m.mu.Unlock()
					},
				})
				clientui.SearchField(c, clientui.SearchFieldOptions{
					Key:         "command-search",
					Query:       &m.commandSearch,
					Label:       msg(c, "settings.commands.searchPlaceholder", nil),
					Placeholder: msg(c, "settings.commands.searchPlaceholder", nil),
					Density:     clientui.DensityComfortable,
				})
				m.mobileProjectRootSelector(c, server, workspace, "commands")
				ui.Text(c, msg(c, "settings.commands.count", map[string]any{"count": len(filtered)})).
					FontSize(13).TextColor(t.TextMuted)
				switch {
				case search != "" && len(filtered) == 0:
					m.commandDashedCard(c, func() {
						ui.Text(c, msg(c, "settings.commands.searchEmpty", nil)).
							FontSize(14).TextColor(t.TextMuted)
					})
				case len(filtered) == 0:
					// The empty state offers the create action, as the
					// reference's does.
					m.commandDashedCard(c, func() {
						ui.Column(c).AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
							ui.Text(c, msg(c, "settings.commands.emptyTitle", nil)).FontWeight(600)
							ui.Text(c, msg(c, "settings.commands.emptyDescription", nil)).
								FontSize(13).TextColor(t.TextMuted)
							if ui.Button(c, msg(c, "settings.commands.new", nil)).
								Height(44).Padding(0, 12).Clicked() {
								m.openCommandForm("")
							}
						})
					})
				default:
					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
						ui.Text(c, msg(c, "settings.commands.installedTitle", nil)).FontWeight(600)
						ui.Text(c, itoa(len(filtered))).FontSize(13).TextColor(t.TextMuted)
					})
					clientui.SettingsListCard(c, func() {
						for i, command := range filtered {
							command := command
							clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
								m.commandRow(c, workspace, command)
							})
						}
					})
				}
			})
		})
	})
	m.refreshCommandDefinitions(server, workspace)
}

// commandScopeLabel names a scope choice the way the scope select shows it.
func (m *Mobile) commandScopeLabel(c *ui.Context, scope string) string {
	if scope == "project" {
		return msg(c, "settings.commands.scopeProject", nil)
	}
	return msg(c, "settings.commands.scopeUser", nil)
}

// commandScopeItems is the scope select's two entries.
func (m *Mobile) commandScopeItems(c *ui.Context) []clientui.SettingsSelectItem {
	return []clientui.SettingsSelectItem{
		{Value: "user", Label: msg(c, "settings.commands.scopeUser", nil)},
		{Value: "project", Label: msg(c, "settings.commands.scopeProject", nil)},
	}
}

// commandDashedCard renders one dashed empty-state card.
func (m *Mobile) commandDashedCard(c *ui.Context, build func()) {
	t := c.Theme()
	ui.Column(c).FillWidth().AlignItems(ui.Center).
		Padding(24, 16, 24, 16).Gap(clientui.Space12).
		BorderStyle(ui.BorderDashed).BorderWidth(1).BorderColor(t.Border).
		Radius(clientui.SettingsCardRadius).Children(func() {
		build()
	})
}

// commandRow renders one command: the terminal tile, the name with its
// argument hint, the description, the enable switch, and, for a Markdown
// file, the whole text block opens the edit form.
func (m *Mobile) commandRow(c *ui.Context, workspace string, command mobileCommandView) {
	t := c.Theme()
	openForm := command.editable()
	enableLabel := msg(c, "settings.commands.enable", nil)
	ui.Row(c).FillWidth().MinHeight(44).AlignItems(ui.Center).Gap(12).Children(func() {
		// The 36x36 rounded tile carries the command's terminal glyph.
		ui.Box(c).Width(36).Height(36).Radius(clientui.SettingsCardRadius).
			Center().Background(t.Background).
			Children(func() {
				ui.Icon(c, icons.TerminalCommand).FontSize(16).TextColor(t.TextMuted)
			})
		click := ui.ButtonBase(c.Key("command-open-" + command.id)).Grow(1).
			Justify(ui.Start).AlignItems(ui.Center).Radius(8)
		if openForm && click.Hovered() {
			click.Background(t.SurfaceHover)
		}
		click.Children(func() {
			ui.Column(c).Gap(2).Children(func() {
				ui.Row(c).Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "/"+command.id).FontWeight(600).FontSize(14).SingleLine()
					if command.argumentHint != "" {
						ui.Text(c, command.argumentHint).FontSize(14).
							TextColor(clientui.TextSubtlest(t)).SingleLine()
					}
				})
				description := command.description
				if description == "" {
					description = msg(c, "settings.commands.noDescription", nil)
				}
				ui.Text(c, description).FontSize(13).TextColor(t.TextMuted).SingleLine()
			})
		})
		if openForm && click.Clicked() {
			m.openCommandForm(command.id)
		}
		enabled := command.enabled
		sw := clientui.Switch(c, &enabled).Label(enableLabel)
		if sw.Changed() {
			m.setCommandEnabled(workspace, command, enabled)
		}
	})
}

// openCommandForm opens the create and edit view: blank for a create, scope
// defaulting to the listing's, prefilled from the listing for an edit. It
// runs on the UI thread.
func (m *Mobile) openCommandForm(id string) {
	form := mobileCommandEditForm{}
	if m.commandScope == "project" {
		form.scope = "project"
	} else {
		form.scope = "user"
	}
	if id != "" {
		server, _, ok := m.activeServer()
		if ok {
			if workspace, has := m.settingsWorkspace(server); has {
				listKey := m.mobileDefListKey(workspace, "commands")
				m.mu.Lock()
				for _, command := range m.commandList[listKey] {
					if command.id == id {
						form = mobileCommandEditForm{
							name:         command.id,
							description:  command.description,
							argumentHint: command.argumentHint,
							prompt:       command.prompt,
							scope:        command.scope,
						}
						break
					}
				}
				m.mu.Unlock()
			}
		}
	}
	m.commandForm = form
	m.commandFormEdit = id
	m.mu.Lock()
	m.commandFormErr = ""
	m.mu.Unlock()
	m.pushSettingsPath(commandFormRoutePath)
}

// commandFormView is the create and edit view, replacing the listing in
// place: a back row to the list, the title with its one-line hint, and the
// command's fields. The server revalidates everything; the local checks keep
// an invalid draft from leaving.
func (m *Mobile) commandFormView(c *ui.Context) {
	t := c.Theme()
	m.mu.Lock()
	busy := m.commandFormBusy
	formErr := m.commandFormErr
	m.mu.Unlock()
	editing := m.commandFormEdit
	title := msg(c, "settings.commands.addNew", nil)
	hintKey := "settings.commands.addHint"
	if editing != "" {
		title = msg(c, "settings.commands.edit", nil)
		hintKey = "settings.commands.editHint"
	}
	backLabel := msg(c, "common.back", nil)
	ui.Column(c.Key("command-form")).Fill().Background(t.Background).Children(func() {
		m.pageTitleBar(c, title, func() {
			if clientui.QuietIcon(c, "command-form-back", backLabel, backLabel, icons.ArrowLeft,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.closeSettingsFormRoute()
			}
		}, nil)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				ui.Text(c, msg(c, hintKey, nil)).TextColor(t.TextMuted).FontSize(13)
				// The name leads; both name and scope lock on an edit — the
				// name stays the file's, the scope stays where the file
				// lives.
				clientui.SettingsField(c, msg(c, "settings.commands.fieldName", nil), func() {
					nameInput := ui.TextInput(c.Key("command-name"), &m.commandForm.name).
						Label(msg(c, "settings.commands.fieldName", nil)).
						Placeholder(msg(c, "settings.commands.namePlaceholder", nil)).
						Disabled(editing != "").FillWidth()
					if editing == "" && m.commandForm.tried && !commandNamePattern.MatchString(strings.TrimSpace(m.commandForm.name)) {
						nameInput.BorderColor(t.Danger)
					}
				})
				if editing == "" && m.commandForm.tried && !commandNamePattern.MatchString(strings.TrimSpace(m.commandForm.name)) {
					if strings.TrimSpace(m.commandForm.name) == "" {
						ui.Text(c, msg(c, "settings.commands.nameRequired", nil)).FontSize(13).TextColor(t.Danger)
					} else {
						ui.Text(c, msg(c, "settings.commands.nameCharacters", nil)).FontSize(13).TextColor(t.Danger)
					}
				}
				clientui.SettingsField(c, msg(c, "settings.commands.fieldScope", nil), func() {
					if editing != "" {
						ui.Box(c).Height(44).Radius(clientui.SettingsSelectRadius).
							Padding(0, clientui.Space12).
							BorderWidth(1).BorderColor(t.Border).Background(clientui.InputSurface(t)).
							AlignItems(ui.Center).Children(func() {
							ui.Text(c, m.commandScopeLabel(c, m.commandForm.scope)).
								FontSize(14).TextColor(t.TextMuted)
						})
						return
					}
					clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
						Key: "command-form-scope", Open: &m.commandFormSelectOpen,
						Value: m.commandScopeLabel(c, m.commandForm.scope),
						Items: m.commandScopeItems(c),
						OnPick: func(choice string) {
							m.commandForm.scope = choice
						},
					})
				})
				clientui.SettingsField(c, msg(c, "settings.commands.fieldDescription", nil), func() {
					ui.TextInput(c.Key("command-description"), &m.commandForm.description).
						Label(msg(c, "settings.commands.fieldDescription", nil)).
						Placeholder(msg(c, "settings.commands.descriptionPlaceholder", nil)).FillWidth()
				})
				clientui.SettingsField(c, msg(c, "settings.commands.fieldArgumentHint", nil), func() {
					ui.TextInput(c.Key("command-argument-hint"), &m.commandForm.argumentHint).
						Label(msg(c, "settings.commands.fieldArgumentHint", nil)).
						Placeholder(msg(c, "settings.commands.argumentHintPlaceholder", nil)).FillWidth()
				})
				clientui.SettingsField(c, msg(c, "settings.commands.fieldPrompt", nil), func() {
					prompt := ui.TextAreaBase(c.Key("command-prompt"), &m.commandForm.prompt).
						MinHeight(112).FillWidth().Radius(8).
						BorderWidth(1).BorderColor(t.Border).Background(t.Background).
						FontSize(clientui.SettingsIntroSize).
						Label(msg(c, "settings.commands.fieldPrompt", nil))
					if m.commandForm.tried && strings.TrimSpace(m.commandForm.prompt) == "" {
						prompt.BorderColor(t.Danger)
					}
				})
				if m.commandForm.tried && strings.TrimSpace(m.commandForm.prompt) == "" {
					ui.Text(c, msg(c, "settings.commands.promptRequired", nil)).FontSize(13).TextColor(t.Danger)
				}
				if formErr != "" {
					ui.Text(c, formErr).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
				}
				ui.Row(c).FillWidth().Gap(clientui.Space8).Children(func() {
					if editing != "" {
						deleting := ui.Button(c, msg(c, "common.delete", nil)).Height(44).Padding(0, 12)
						deleting.TextColor(t.Danger)
						if deleting.Clicked() {
							m.mu.Lock()
							m.commandDeleteOpen = true
							m.commandDeleteID = editing
							m.mu.Unlock()
						}
					}
					ui.Spacer(c)
					if ui.Button(c, msg(c, "common.save", nil)).
						Disabled(busy || !m.commandForm.valid(editing != "")).Height(44).Padding(0, 12).Clicked() {
						m.commandForm.tried = true
						if server, _, ok := m.activeServer(); ok {
							if workspace, has := m.settingsWorkspace(server); has {
								m.submitCommandForm(server, workspace, editing)
							}
						}
					}
					if ui.Button(c, msg(c, "common.cancel", nil)).Height(44).Padding(0, 12).Clicked() {
						m.closeSettingsFormRoute()
					}
				})
			})
		})
	})
}

// commandDeleteDialog confirms the delete: the command's file goes away, and
// the composer's slash token stops expanding.
func (m *Mobile) commandDeleteDialog(c *ui.Context) {
	if !m.commandDeleteOpen {
		return
	}
	name := m.commandDeleteID
	m.mu.Lock()
	busy := m.commandDeleteBusy
	m.mu.Unlock()
	m.settingsConfirmOverlay(c, "commands-delete",
		msg(c, "settings.commands.deleteTitle", nil),
		msg(c, "settings.commands.deleteBody", map[string]any{"name": "/" + name}),
		msg(c, "common.delete", nil), true,
		func() {
			if busy {
				return
			}
			if server, _, ok := m.activeServer(); ok {
				if workspace, has := m.settingsWorkspace(server); has {
					m.submitCommandDelete(server, workspace, name)
				}
			}
		},
		func() { m.commandDeleteOpen = false })
}

// refreshCommandDefinitions fetches the workspace's resolved definitions
// once, the tried-map discipline the data pages share: the mark goes on
// before the fetch leaves, and an error takes it off so a later build
// retries.
func (m *Mobile) refreshCommandDefinitions(server *clientcore.ServerCore, workspace string) {
	listKey := m.mobileDefListKey(workspace, "commands")
	m.mu.Lock()
	tok, start := clientcore.BeginFetchGate(&m.commandTried, listKey, server.ConfigStamp())
	m.mu.Unlock()
	if !start {
		return
	}
	go func() {
		list, err := server.Connection().CommandDefinitions(context.Background(), workspace, m.mobileDefRootArgs(workspace, "commands")...)
		m.onMain(func() {
			m.mu.Lock()
			if !clientcore.DoneFetchGate(&m.commandTried, listKey, tok) {
				m.mu.Unlock()
				return
			}
			if err != nil {
				m.commandErr = err.Error()
				m.mu.Unlock()
				return
			}
			m.commandErr = ""
			// The wire entry is copied field by field, unnamed: the shell
			// reaches the wire through clientcore only.
			views := make([]mobileCommandView, 0, len(list.Items))
			for _, item := range list.Items {
				views = append(views, mobileCommandView{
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
			if m.commandList == nil {
				m.commandList = map[string][]mobileCommandView{}
			}
			m.commandList[listKey] = views
			m.mu.Unlock()
		})
	}()
}

// setCommandEnabled flips one command's enabled state at once, so the switch
// never rebounds, and lets the refetch carry the server's truth.
func (m *Mobile) setCommandEnabled(workspace string, command mobileCommandView, enabled bool) {
	listKey := m.mobileDefListKey(workspace, "commands")
	m.mu.Lock()
	for i, listed := range m.commandList[listKey] {
		if listed.id == command.id {
			m.commandList[listKey][i].enabled = enabled
			break
		}
	}
	m.mu.Unlock()
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		_, err := server.Connection().SetCommandEnabled(context.Background(), workspace, command.id, enabled, m.mobileDefRootArgs(workspace, "commands")...)
		m.onMain(func() {
			m.mu.Lock()
			if err != nil {
				m.commandErr = err.Error()
			}
			clientcore.ResetFetchGate(&m.commandTried, listKey)
			m.mu.Unlock()
			if err == nil {
				m.invalidateSlashCatalog(workspace)
			}
		})
	}()
}

// submitCommandForm creates or updates the command. It runs off the UI
// thread.
func (m *Mobile) submitCommandForm(server *clientcore.ServerCore, workspace, editing string) {
	listKey := m.mobileDefListKey(workspace, "commands")
	m.mu.Lock()
	busy := m.commandFormBusy
	m.mu.Unlock()
	if busy {
		return
	}
	input := clientkit.CommandInput{
		Name:         strings.TrimSpace(m.commandForm.name),
		Description:  strings.TrimSpace(m.commandForm.description),
		ArgumentHint: strings.TrimSpace(m.commandForm.argumentHint),
		Prompt:       strings.TrimSpace(m.commandForm.prompt),
		Scope:        m.commandForm.scope,
	}
	if editing == "" && m.mobileDefExtraRoot(workspace, "commands") {
		input.Scope = "project"
	}
	m.mu.Lock()
	m.commandFormBusy = true
	m.commandFormErr = ""
	m.mu.Unlock()
	go func() {
		var err error
		if editing != "" {
			_, err = server.Connection().UpdateCommandDefinition(context.Background(), workspace, editing, input, m.mobileDefRootArgs(workspace, "commands")...)
		} else {
			_, err = server.Connection().CreateCommandDefinition(context.Background(), workspace, input, m.mobileDefRootArgs(workspace, "commands")...)
		}
		m.onMain(func() {
			m.mu.Lock()
			m.commandFormBusy = false
			if err != nil {
				m.commandFormErr = err.Error()
				m.mu.Unlock()
				return
			}
			m.commandFormEdit = ""
			clientcore.ResetFetchGate(&m.commandTried, listKey)
			m.mu.Unlock()
			m.leaveSettingsFormPath(commandFormRoutePath)
			m.invalidateSlashCatalog(workspace)
		})
	}()
}

// submitCommandDelete deletes the command's file. It runs off the UI thread.
func (m *Mobile) submitCommandDelete(server *clientcore.ServerCore, workspace, id string) {
	listKey := m.mobileDefListKey(workspace, "commands")
	m.mu.Lock()
	busy := m.commandDeleteBusy
	m.mu.Unlock()
	if busy {
		return
	}
	m.mu.Lock()
	m.commandDeleteBusy = true
	m.mu.Unlock()
	go func() {
		err := server.Connection().DeleteCommandDefinition(context.Background(), workspace, id, m.mobileDefRootArgs(workspace, "commands")...)
		m.onMain(func() {
			m.mu.Lock()
			m.commandDeleteBusy = false
			if err != nil {
				m.commandErr = err.Error()
				m.mu.Unlock()
				return
			}
			m.commandDeleteOpen = false
			m.commandDeleteID = ""
			clientcore.ResetFetchGate(&m.commandTried, listKey)
			m.mu.Unlock()
			m.leaveSettingsFormPath(commandFormRoutePath)
			m.invalidateSlashCatalog(workspace)
		})
	}()
}
