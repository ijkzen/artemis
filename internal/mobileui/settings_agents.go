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

// The Agents page: the profiles the server resolves in three groups —
// built-ins, project files, and the user's — the create and edit views
// replacing the listing in place, and the delete confirmation. A built-in or
// inline profile's model and thought level override in place; only a global
// definition file edits, toggles, or deletes.

// mobileAgentView is one profile for the page.
type mobileAgentView struct {
	id           string
	name         string
	description  string
	model        string
	mode         string
	thoughtLevel string
	prompt       string
	tools        []string
	denyTools    []string
	builtin      bool
	scope        string
	source       string
	path         string
	enabled      bool
}

// editable reports whether the profile is a global agent definition file the
// page may edit, toggle, or delete.
func (a mobileAgentView) editable() bool {
	return a.source == "file" && a.scope == "global"
}

// overrideable reports whether the profile's model and thought level are
// overridden in place: a built-in or inline configuration profile, whose
// values live in the global configuration rather than a file.
func (a mobileAgentView) overrideable() bool {
	return !a.editable() && a.scope == "global" &&
		(a.source == "builtin" || a.source == "config")
}

// matches reports whether the profile answers the search query, by the same
// fields the reference's haystack carries.
func (a mobileAgentView) matches(query string) bool {
	normalized := strings.ToLower(strings.TrimSpace(query))
	if normalized == "" {
		return true
	}
	parts := []string{a.name, a.description, a.model, a.thoughtLevel, a.scope, a.source, a.path}
	parts = append(parts, a.tools...)
	parts = append(parts, a.denyTools...)
	return strings.Contains(strings.ToLower(strings.Join(parts, " ")), normalized)
}

// mobileAgentGroups is the page's three groups, in their fixed order.
type mobileAgentGroups struct {
	builtin []mobileAgentView
	project []mobileAgentView
	user    []mobileAgentView
}

// groupAgents splits the listing into the three groups. The user group holds
// the global agent files plus the inline configuration agents, both authored
// by the user; only the files are editable.
func groupAgents(items []mobileAgentView, query string) mobileAgentGroups {
	var groups mobileAgentGroups
	for _, agent := range items {
		if !agent.matches(query) {
			continue
		}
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

// agentBadgeLabel renders one badge pill, the row's quiet chips: a rounded
// surface pill with a hairline ring (the reference's AgentBadge).
func agentBadge(c *ui.Context, text string) ui.Element {
	t := c.Theme()
	pill := ui.Box(c).AlignItems(ui.Center).Radius(6).
		Background(t.Surface).BorderWidth(1).BorderColor(t.Border).
		Padding(0, 6).Height(20)
	pill.Children(func() {
		ui.Text(c, text).FontSize(12).TextColor(t.TextMuted)
	})
	return pill
}

// agentNamePattern is the name the server accepts, checked locally so an
// invalid draft never leaves the form.
var agentNamePattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// boolRef is one addressable boolean, the per-row menu and checkbox state the
// build rebinds through.
type boolRef struct{ v bool }

// agentToolOptions is the checkbox grid's rows, the server's core tool set
// pinned from internal/tool. Risky marks the tools that change the workspace
// (the reference's red dot).
var agentToolOptions = []struct {
	name  string
	risky bool
}{
	{"read", false},
	{"edit", true},
	{"write", true},
	{"shell", true},
	{"skill", false},
	{"subagent", false},
	{"todo", false},
	{"question", false},
	{"CronCreate", false},
	{"CronUpdate", false},
	{"CronList", false},
	{"CronDelete", false},
	{"CronPauseSelf", false},
}

// mobileAgentEditForm is the form view's fields, owned by the UI thread. The
// tools section is the reference's mode switch: all of them, or the grid's
// checks plus the names the file carried that the grid does not list.
type mobileAgentEditForm struct {
	name           string
	description    string
	mode           string
	model          string
	thoughtLevel   string
	toolsAll       bool
	toolRefs       []*boolRef
	preservedTools []string
	prompt         string
	tried          bool
}

// valid reports whether the draft may leave the form, by the server's name
// rules.
func (f mobileAgentEditForm) valid() bool {
	return len(f.name) >= 3 && len(f.name) <= 50 && agentNamePattern.MatchString(f.name) &&
		strings.TrimSpace(f.description) != "" && strings.TrimSpace(f.prompt) != ""
}

// toolsOf renders the draft's tools field: nil in the all-tools mode, and
// otherwise the checked grid names plus the preserved ones.
func (f mobileAgentEditForm) toolsOf() []string {
	if f.toolsAll {
		return nil
	}
	var tools []string
	for i, option := range agentToolOptions {
		if f.toolRefs[i].v {
			tools = append(tools, option.name)
		}
	}
	for _, name := range f.preservedTools {
		known := false
		for _, option := range agentToolOptions {
			if option.name == name {
				known = true
				break
			}
		}
		if !known {
			tools = append(tools, name)
		}
	}
	return tools
}

// agentsSettingsPage is the Agents category's page.
func (m *Mobile) agentsSettingsPage(c *ui.Context) {
	if m.agentFormOpen {
		m.agentFormView(c)
		return
	}
	t := c.Theme()
	server, _, ok := m.activeServer()
	if !ok {
		ui.Column(c.Key("settings-agents")).Fill().Background(t.Background).Children(func() {
			m.settingsPageBar(c, "agents", nil)
			m.settingsNotePage(c, "agents", "settings.servers.none")
		})
		return
	}
	workspace, hasWorkspace := m.settingsWorkspace(server)
	if !hasWorkspace {
		ui.Column(c.Key("settings-agents")).Fill().Background(t.Background).Children(func() {
			m.settingsPageBar(c, "agents", nil)
			m.settingsNotePage(c, "agents", "settings.servers.none")
		})
		return
	}
	m.mu.Lock()
	tried := m.agentTried[workspace]
	list := m.agentList[workspace]
	agentsErr := m.agentErr
	m.mu.Unlock()
	newLabel := msg(c, "settings.agents.new", nil)
	refreshLabel := msg(c, "settings.agents.refresh", nil)
	ui.Column(c.Key("settings-agents")).Fill().Background(t.Background).Children(func() {
		m.settingsPageBar(c, "agents", func() {
			if clientui.QuietIcon(c, "agents-refresh", refreshLabel, refreshLabel, icons.RefreshCw,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.mu.Lock()
				delete(m.agentTried, workspace)
				m.mu.Unlock()
			}
			if clientui.QuietIcon(c, "agents-new", newLabel, newLabel, icons.Plus,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.openAgentForm("")
			}
		})
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.settingsIntro(c, "agents")
				if agentsErr != "" {
					ui.Text(c, agentsErr).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
				}
				// The header keeps the reference's line: the count, then the
				// search the listing filters by.
				ui.Text(c, msg(c, "settings.agents.count", map[string]any{"count": len(list)})).
					FontSize(13).TextColor(t.TextMuted)
				clientui.SearchField(c, clientui.SearchFieldOptions{
					Key:     "agents-search",
					Query:   &m.agentQuery,
					Label:   msg(c, "settings.agents.search", nil),
					Density: clientui.DensityComfortable,
				})
				// An empty built-in or project group renders nothing, as the
				// reference's sections do; the user group always does, so its
				// empty state can offer the create action.
				groups := groupAgents(list, m.agentQuery)
				if len(groups.builtin) > 0 {
					m.agentGroupCard(c, msg(c, "settings.agents.groupBuiltin", nil), groups.builtin, false)
				}
				if len(groups.project) > 0 {
					m.agentGroupCard(c, msg(c, "settings.agents.groupProject", nil), groups.project, false)
				}
				m.agentGroupCard(c, msg(c, "settings.agents.groupUser", nil), groups.user, true)
			})
		})
	})
	if !tried {
		m.refreshAgents(server, workspace)
	}
}

// agentGroupCard renders one group's titled card. The user group's empty
// state is the dashed centered box; the create and refresh actions ride the
// page's top bar.
func (m *Mobile) agentGroupCard(c *ui.Context, title string, items []mobileAgentView, user bool) {
	t := c.Theme()
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
		ui.Text(c, title).FontWeight(600).FontSize(13).TextColor(t.TextMuted)
		ui.Text(c, msg(c, "settings.agents.itemsCount", map[string]any{"count": len(items)})).
			FontSize(13).TextColor(t.TextMuted)
	})
	if len(items) == 0 {
		// The reference's empty state: a dashed bordered box, centered
		// title, description, and create action.
		empty := ui.Column(c.Key("agents-empty")).FillWidth().Radius(clientui.SettingsCardRadius).
			BorderWidth(1).BorderColor(t.Border).BorderStyle(ui.BorderDashed).
			Padding(24, 16).AlignItems(ui.Center).Gap(8)
		empty.Children(func() {
			ui.Text(c, msg(c, "settings.agents.emptyUser", nil)).FontSize(14).
				TextColor(t.TextMuted)
			if strings.TrimSpace(m.agentQuery) == "" {
				if ui.Button(c, msg(c, "settings.agents.create", nil)).Height(44).Padding(0, 12).Clicked() {
					m.openAgentForm("")
				}
			}
		})
		return
	}
	clientui.SettingsListCard(c, func() {
		for i, agent := range items {
			agent := agent
			clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
				m.agentRow(c, agent)
			})
		}
	})
}

// agentRow renders one profile: the name with its actions, the badges, the
// description, and, for an overrideable profile, the model and thought-level
// override selects stacked under the text.
func (m *Mobile) agentRow(c *ui.Context, agent mobileAgentView) {
	t := c.Theme()
	server, _, ok := m.activeServer()
	workspace, hasWorkspace := "", false
	if ok {
		workspace, hasWorkspace = m.settingsWorkspace(server)
	}
	editable := agent.editable() && ok && hasWorkspace
	enableLabel := msg(c, "settings.agents.enable", nil)
	editLabel := msg(c, "settings.agents.edit", nil)
	deleteLabel := msg(c, "common.delete", nil)
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, agent.name).Grow(1).FontSize(15)
			if editable {
				enabled := agent.enabled
				sw := clientui.Switch(c, &enabled).Label(enableLabel)
				if sw.Changed() {
					m.setAgentEnabled(workspace, agent, enabled)
				}
				if clientui.QuietIcon(c, "agent-edit-"+agent.id, editLabel, editLabel, icons.Pencil,
					clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
					m.openAgentForm(agent.id)
				}
				if clientui.QuietIcon(c, "agent-delete-"+agent.id, deleteLabel, deleteLabel, icons.Trash,
					clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
					m.mu.Lock()
					m.agentDeleteOpen = true
					m.agentDeleteID = agent.id
					m.mu.Unlock()
				}
			}
		})
		// The badge row: the state and source chips, then the tools summary
		// and, for a file profile, its model.
		ui.Row(c).FillWidth().Gap(4).AlignItems(ui.Center).Children(func() {
			if !agent.enabled {
				agentBadge(c, msg(c, "settings.providers.disabled", nil))
			}
			if agent.source == "config" {
				agentBadge(c, msg(c, "settings.agents.sourceConfig", nil))
			}
			agentBadge(c, agentToolsLabel(c, agent))
			if agent.model != "" {
				agentBadge(c, agent.model)
			}
		})
		if agent.description != "" {
			ui.Text(c, agent.description).TextColor(t.TextMuted).FontSize(13).Grow(1).SingleLine()
		}
		if !editable && agent.overrideable() && ok && hasWorkspace {
			// One composer-shaped trigger opens the composer model picker in a
			// touch sheet (plus the settings-only inherit row), patching at once.
			m.agentOverridePicker(c, workspace, agent)
		}
	})
}

// agentToolsLabel is the row's tools summary, by the reference's semantics:
// the badge reads the allowlist alone — nil (or a `*` deny) is all of them,
// an empty allowlist is none, and the rest counts. A denied tool does not
// make the profile tool-less.
func agentToolsLabel(c *ui.Context, agent mobileAgentView) string {
	if agent.tools == nil {
		return msg(c, "settings.agents.toolsAll", nil)
	}
	if len(agent.tools) == 0 {
		return msg(c, "settings.agents.toolsNone", nil)
	}
	return msg(c, "settings.agents.toolsCount", map[string]any{"count": len(agent.tools)})
}

// openAgentForm opens the edit view: blank for a create, prefilled from the
// listing for an edit. It runs on the UI thread.
func (m *Mobile) openAgentForm(id string) {
	form := mobileAgentEditForm{toolsAll: true}
	if id != "" {
		server, _, ok := m.activeServer()
		if ok {
			if workspace, has := m.settingsWorkspace(server); has {
				m.mu.Lock()
				for _, agent := range m.agentList[workspace] {
					if agent.id == id {
						form = mobileAgentEditForm{
							name:         agent.name,
							description:  agent.description,
							mode:         agent.mode,
							model:        agent.model,
							thoughtLevel: agent.thoughtLevel,
							prompt:       agent.prompt,
							toolsAll:     agent.tools == nil,
							preservedTools: preservedToolNames(agent.tools,
								append([]string(nil), agent.denyTools...)),
						}
						form.toolRefs = agentToolRefs(form.toolsAll, agent.tools)
						break
					}
				}
				m.mu.Unlock()
			}
		}
	}
	if form.toolRefs == nil {
		form.toolRefs = agentToolRefs(form.toolsAll, nil)
	}
	m.agentForm = form
	m.agentFormEdit = id
	m.agentFormOpen = true
	m.mu.Lock()
	m.agentFormErr = ""
	m.mu.Unlock()
}

// agentToolRefs allocates the grid's check state, the known names checked
// when the tools are custom.
func agentToolRefs(all bool, tools []string) []*boolRef {
	refs := make([]*boolRef, len(agentToolOptions))
	checked := map[string]bool{}
	for _, tool := range tools {
		checked[tool] = true
	}
	for i, option := range agentToolOptions {
		refs[i] = &boolRef{v: !all && checked[option.name]}
	}
	return refs
}

// preservedToolNames lists the loaded tools the grid does not name, so a
// save carries them (the reference's preservedTools). Denied names are not
// tools of the allowlist; the daemon carries the file's deny entries itself.
func preservedToolNames(tools, deny []string) []string {
	if tools == nil {
		return nil
	}
	known := map[string]bool{}
	for _, option := range agentToolOptions {
		known[option.name] = true
	}
	denied := map[string]bool{}
	for _, tool := range deny {
		denied[tool] = true
	}
	var preserved []string
	for _, tool := range tools {
		if !known[tool] && !denied[tool] {
			preserved = append(preserved, tool)
		}
	}
	return preserved
}

// agentFormView is the create and edit view, replacing the listing in place:
// a back row to the list, the title with its one-line hint, and the
// profile's fields. The server revalidates everything; the local checks keep
// an invalid draft from leaving.
func (m *Mobile) agentFormView(c *ui.Context) {
	t := c.Theme()
	m.mu.Lock()
	busy := m.agentFormBusy
	formErr := m.agentFormErr
	m.mu.Unlock()
	editing := m.agentFormEdit
	title := msg(c, "settings.agents.newTitle", nil)
	hintKey := "settings.agents.addHint"
	if editing != "" {
		title = msg(c, "settings.agents.editTitle", nil)
		hintKey = "settings.agents.editHint"
	}
	backLabel := msg(c, "common.back", nil)
	ui.Column(c.Key("agent-form")).Fill().Background(t.Background).Children(func() {
		m.pageTitleBar(c, title, func() {
			if clientui.QuietIcon(c, "agent-form-back", backLabel, backLabel, icons.ArrowLeft,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.agentFormOpen = false
			}
		}, nil)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				ui.Text(c, msg(c, hintKey, nil)).TextColor(t.TextMuted).FontSize(13)
				m.agentField(c, msg(c, "settings.agents.fieldName", nil), true, func() {
					ui.TextInput(c.Key("agent-name"), &m.agentForm.name).
						Label(msg(c, "settings.agents.fieldName", nil)).
						Placeholder(msg(c, "settings.agents.namePlaceholder", nil)).FillWidth()
				})
				m.agentField(c, msg(c, "settings.agents.fieldDescription", nil), true, func() {
					ui.TextInput(c.Key("agent-description"), &m.agentForm.description).
						Label(msg(c, "settings.agents.fieldDescription", nil)).
						Placeholder(msg(c, "settings.agents.descriptionPlaceholder", nil)).FillWidth()
				})
				m.agentField(c, msg(c, "settings.agents.fieldModelThought", nil), false, func() {
					// Local draft pair only; Save still performs the write.
					m.mobileAgentModelPicker(c, "agent-form-model-picker", "form", "",
						func() (string, string) { return m.agentForm.model, m.agentForm.thoughtLevel },
						func(model, thought string) {
							m.agentForm.model, m.agentForm.thoughtLevel = model, thought
						})
				})
				m.agentField(c, msg(c, "settings.agents.fieldMode", nil), false, func() {
					clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
						Key: "agent-mode", Open: &m.agentSelectOpen,
						Value: m.agentForm.mode, Items: m.agentModeItems(c),
						OnPick: func(choice string) {
							m.agentForm.mode = choice
						},
					})
				})
				m.agentToolsSection(c)
				m.agentField(c, msg(c, "settings.agents.fieldPrompt", nil), true, func() {
					prompt := ui.TextAreaBase(c.Key("agent-prompt"), &m.agentForm.prompt).
						MinHeight(200).FillWidth().Radius(8).
						BorderWidth(1).BorderColor(t.Border).Background(t.Background).
						Padding(10, 12).
						FontSize(clientui.SettingsIntroSize).
						Label(msg(c, "settings.agents.fieldPrompt", nil))
					if m.agentForm.tried && strings.TrimSpace(m.agentForm.prompt) == "" {
						prompt.BorderColor(t.Danger)
					}
				})
				if formErr != "" {
					ui.Text(c, formErr).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
				}
				ui.Row(c).FillWidth().Gap(clientui.Space8).Children(func() {
					if editing != "" {
						deleting := ui.Button(c, msg(c, "common.delete", nil)).Height(44).Padding(0, 12)
						deleting.TextColor(t.Danger)
						if deleting.Clicked() {
							m.mu.Lock()
							m.agentDeleteOpen = true
							m.agentDeleteID = editing
							m.mu.Unlock()
						}
					}
					ui.Spacer(c)
					if ui.Button(c, msg(c, "common.save", nil)).
						Disabled(busy || !m.agentForm.valid()).Height(44).Padding(0, 12).Clicked() {
						m.agentForm.tried = true
						if server, _, ok := m.activeServer(); ok {
							if workspace, has := m.settingsWorkspace(server); has {
								m.submitAgentForm(server, workspace, editing)
							}
						}
					}
					if ui.Button(c, msg(c, "common.cancel", nil)).Height(44).Padding(0, 12).Clicked() {
						m.agentFormOpen = false
					}
				})
			})
		})
	})
}

// agentField renders a form field: its label, a red star when required, and
// the control four DIPs under it.
func (m *Mobile) agentField(c *ui.Context, label string, required bool, build func()) {
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(clientui.Space4).Children(func() {
		ui.Row(c).FillWidth().Gap(2).AlignItems(ui.Center).Children(func() {
			ui.Text(c, label).FontSize(12).TextColor(t.TextMuted)
			if required {
				ui.Text(c, "*").FontSize(12).TextColor(t.Danger).Label(label + " *")
			}
		})
		build()
	})
}

// agentModelPickerUI holds one settings model picker's sheet open flag and
// browse/slider state between frames.
type agentModelPickerUI struct {
	open  bool
	state clientui.ModelPickerState
}

// agentModelPicker returns the addressable picker state for one row or form
// key, allocating it on first use. View thread only, like agentMenuRef.
func (m *Mobile) agentModelPicker(key string) *agentModelPickerUI {
	if m.agentModelPickers == nil {
		m.agentModelPickers = make(map[string]*agentModelPickerUI)
	}
	p := m.agentModelPickers[key]
	if p == nil {
		p = &agentModelPickerUI{}
		m.agentModelPickers[key] = p
	}
	return p
}

// agentOverridePicker renders one overrideable row's model+thought-level
// trigger, opening the composer model picker in a bottom sheet plus the
// settings-only inherit row. Every choice patches the override at once.
func (m *Mobile) agentOverridePicker(c *ui.Context, workspace string, agent mobileAgentView) {
	m.mobileAgentModelPicker(c, "agents-model-"+agent.id, "row:"+workspace+"/"+agent.id, agent.name,
		func() (string, string) {
			m.mu.Lock()
			defer m.mu.Unlock()
			for _, listed := range m.agentList[workspace] {
				if listed.id == agent.id {
					return listed.model, listed.thoughtLevel
				}
			}
			return agent.model, agent.thoughtLevel
		},
		func(model, thought string) {
			m.setAgentOverride(workspace, agent, model, thought)
		})
}

// mobileAgentModelPicker builds the shared mobile composer trigger and bottom
// sheet with ModelPickerBody for a settings control. Model and thought level
// travel as one pair reference (`provider/model#variant`, or "" for inherit).
// A non-empty agentName gives row triggers a per-profile accessible name.
func (m *Mobile) mobileAgentModelPicker(c *ui.Context, key, stateKey, agentName string, pair func() (string, string), commit func(model, thought string)) {
	picker := m.agentModelPicker(stateKey)
	curModel, curThought := pair()
	models := m.agentModelOptions()
	inheritLabel := msg(c, "settings.agents.modelInherit", nil)
	if clientui.MobileModelPickerTrigger(c, key, models, clientui.PairModelReference(curModel, curThought),
		inheritLabel, false, func(label string) string {
			if agentName != "" {
				return msg(c, "settings.agents.rowModelPicker", map[string]any{"agent": agentName, "model": label})
			}
			return msg(c, "settings.agents.modelPicker", map[string]any{"model": label})
		}) {
		picker.open = true
	}
	if !picker.open {
		picker.state.SeedOnOpen(false, nil, "")
		return
	}
	picker.state.SeedOnOpen(true, models, clientui.PairModelReference(curModel, curThought))
	clientui.MobileSheet(c, &picker.open, clientui.MobileSheetOptions{
		FitContent: true,
		MaxWidth:   480,
		Label:      msg(c, "settings.agents.modelPanel", nil),
	}, func() {
		ui.Column(c).Padding(4, 16, 24, 16).Gap(8).FillWidth().Children(func() {
			ui.Text(c, msg(c, "settings.agents.fieldModelThought", nil)).FontSize(20).FontWeight(600)
			clientui.ModelPickerBody(c, &picker.state, clientui.ModelPickerOptions{
				Models:        m.agentModelOptions,
				Current:       func() string { return clientui.PairModelReference(curModel, curThought) },
				ProviderTitle: m.providerTitle,
				Apply: func(reference string) {
					base, variant := "", ""
					if reference != "" {
						base, variant = clientcore.SplitModelReference(reference)
					}
					curModel, curThought = base, variant
					commit(base, variant)
				},
				RowHeight:    clientui.ModelPickerTouchRowHeight,
				SliderHeight: clientui.ModelPickerTouchRowHeight,
				InheritRow: func(selected bool) bool {
					return clientui.MobileInheritRow(c, inheritLabel, selected,
						clientui.ModelPickerTouchRowHeight)
				},
				Row: func(model clientui.ModelOption, selected bool) bool {
					return clientui.MobileModelRow(c, model, selected, clientui.ModelPickerTouchRowHeight)
				},
			})
		})
	})
}

// agentToolsSection is the tools section: the all-or-custom mode and, in the
// custom mode, the grid of the server's core tools with the risky ones
// marked.
func (m *Mobile) agentToolsSection(c *ui.Context) {
	t := c.Theme()
	modeItems := []clientui.SettingsSelectItem{
		{Value: "all", Label: msg(c, "settings.agents.toolsAll", nil)},
		{Value: "custom", Label: msg(c, "settings.agents.toolsModeCustom", nil)},
	}
	mode := "all"
	if !m.agentForm.toolsAll {
		mode = "custom"
	}
	ref := m.agentMenuRef("agent-tools-mode")
	clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
		Key: "agent-tools-mode", Open: &ref.v, Value: mode, Items: modeItems,
		OnPick: func(choice string) {
			m.agentForm.toolsAll = choice == "all"
			if !m.agentForm.toolsAll {
				for _, check := range m.agentForm.toolRefs {
					check.v = true
				}
			}
		},
	})
	ui.Text(c, msg(c, "settings.agents.toolsHint", nil)).FontSize(13).TextColor(t.TextMuted)
	if m.agentForm.toolsAll {
		return
	}
	grid := ui.Column(c).FillWidth().Radius(8).BorderWidth(1).
		BorderColor(t.Border).Background(t.Surface).Padding(4)
	grid.Children(func() {
		for row := 0; row*2 < len(agentToolOptions); row++ {
			start := row * 2
			ui.Row(c.Key("agents-tool-row-" + itoa(row))).FillWidth().Children(func() {
				for i := start; i < start+2 && i < len(agentToolOptions); i++ {
					option := agentToolOptions[i]
					check := m.agentForm.toolRefs[i]
					ui.Column(c.Key("agents-tool-" + option.name)).Grow(1).Children(func() {
						ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(4, 8).Children(func() {
							ui.Checkbox(c, &check.v, option.name)
							ui.Text(c, option.name).FontSize(14)
							if option.risky {
								// The risky dot rides the cell's trailing
								// edge, as the reference's ml-auto dot does.
								ui.Spacer(c)
								ui.Box(c).Width(6).Height(6).Radius(3).Background(t.Danger)
							}
						})
					})
				}
			})
		}
	})
}

// agentMenuRef returns one addressable open flag per row control, so a menu
// stays open across frames.
func (m *Mobile) agentMenuRef(key string) *boolRef {
	if m.agentRowMenus == nil {
		m.agentRowMenus = map[string]*boolRef{}
	}
	ref := m.agentRowMenus[key]
	if ref == nil {
		ref = &boolRef{}
		m.agentRowMenus[key] = ref
	}
	return ref
}

// agentModelOptions is the model catalog the selects read, the composer
// picker's own list.
func (m *Mobile) agentModelOptions() []clientui.ModelOption {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]clientui.ModelOption(nil), m.models...)
}

// agentModeItems is the mode select's three entries.
func (m *Mobile) agentModeItems(c *ui.Context) []clientui.SettingsSelectItem {
	return []clientui.SettingsSelectItem{
		{Value: "", Label: msg(c, "settings.agents.modeAll", nil)},
		{Value: "primary", Label: msg(c, "settings.agents.modePrimary", nil)},
		{Value: "subagent", Label: msg(c, "settings.agents.modeSubagent", nil)},
	}
}

// agentDeleteDialog confirms the delete: the profile's file goes away, and
// the sessions can no longer select it.
func (m *Mobile) agentDeleteDialog(c *ui.Context) {
	if !m.agentDeleteOpen {
		return
	}
	name := m.agentDeleteID
	m.mu.Lock()
	busy := m.agentDeleteBusy
	m.mu.Unlock()
	m.settingsConfirmOverlay(c, "agents-delete",
		msg(c, "settings.agents.deleteTitle", map[string]any{"name": name}),
		msg(c, "settings.agents.deleteBody", nil),
		msg(c, "common.delete", nil), true,
		func() {
			if busy {
				return
			}
			if server, _, ok := m.activeServer(); ok {
				if workspace, has := m.settingsWorkspace(server); has {
					m.submitAgentDelete(server, workspace, name)
				}
			}
		},
		func() { m.agentDeleteOpen = false })
}

// refreshAgents fetches the workspace's resolved profiles once, the
// tried-map discipline the data pages share: the mark goes on before the
// fetch leaves, and an error takes it off so a later build retries.
func (m *Mobile) refreshAgents(server *clientcore.ServerCore, workspace string) {
	m.mu.Lock()
	if m.agentTried == nil {
		m.agentTried = map[string]bool{}
	}
	m.agentTried[workspace] = true
	m.mu.Unlock()
	go func() {
		list, err := server.Connection().AgentDefinitions(context.Background(), workspace)
		m.onMain(func() {
			m.mu.Lock()
			if err != nil {
				m.agentErr = err.Error()
				delete(m.agentTried, workspace)
				m.mu.Unlock()
				return
			}
			m.agentErr = ""
			// The wire entry is copied field by field, unnamed: the shell
			// reaches the wire through clientcore only.
			views := make([]mobileAgentView, 0, len(list.Items))
			for _, item := range list.Items {
				view := mobileAgentView{
					id:           item.ID,
					name:         item.Name,
					description:  item.Description,
					model:        item.Model.Or(""),
					mode:         string(item.Mode.Or("")),
					thoughtLevel: item.ThoughtLevel.Or(""),
					prompt:       item.Prompt,
					builtin:      item.Builtin,
					scope:        string(item.Scope),
					source:       string(item.Source),
					path:         item.Path.Or(""),
					enabled:      item.Enabled,
				}
				if len(item.Tools) > 0 {
					view.tools = append([]string(nil), item.Tools...)
				}
				if len(item.DenyTools) > 0 {
					view.denyTools = append([]string(nil), item.DenyTools...)
				}
				views = append(views, view)
			}
			if m.agentList == nil {
				m.agentList = map[string][]mobileAgentView{}
			}
			m.agentList[workspace] = views
			m.mu.Unlock()
		})
	}()
}

// setAgentEnabled flips one profile's enabled state at once, so the switch
// never rebounds, and lets the refetch carry the server's truth.
func (m *Mobile) setAgentEnabled(workspace string, agent mobileAgentView, enabled bool) {
	m.mu.Lock()
	for i, listed := range m.agentList[workspace] {
		if listed.id == agent.id {
			m.agentList[workspace][i].enabled = enabled
			break
		}
	}
	m.mu.Unlock()
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		_, err := server.Connection().SetAgentEnabled(context.Background(), workspace, agent.id, enabled)
		m.onMain(func() {
			m.mu.Lock()
			if err != nil {
				m.agentErr = err.Error()
			}
			delete(m.agentTried, workspace)
			m.mu.Unlock()
		})
	}()
}

// setAgentOverride writes a built-in or inline profile's model and
// thought-level override at once, the row's optimistic flip, and lets the
// refetch carry the server's truth.
func (m *Mobile) setAgentOverride(workspace string, agent mobileAgentView, model, thought string) {
	m.mu.Lock()
	for i, listed := range m.agentList[workspace] {
		if listed.id == agent.id {
			m.agentList[workspace][i].model = model
			m.agentList[workspace][i].thoughtLevel = thought
			break
		}
	}
	m.mu.Unlock()
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		_, err := server.Connection().SetAgentOverride(context.Background(), workspace, agent.id, model, thought)
		m.onMain(func() {
			m.mu.Lock()
			if err != nil {
				m.agentErr = err.Error()
			}
			delete(m.agentTried, workspace)
			m.mu.Unlock()
		})
	}()
}

// submitAgentForm creates or updates the profile. It runs off the UI thread.
func (m *Mobile) submitAgentForm(server *clientcore.ServerCore, workspace, editing string) {
	m.mu.Lock()
	busy := m.agentFormBusy
	m.mu.Unlock()
	if busy {
		return
	}
	input := clientkit.AgentInput{
		Name:         strings.TrimSpace(m.agentForm.name),
		Description:  strings.TrimSpace(m.agentForm.description),
		Mode:         m.agentForm.mode,
		Model:        strings.TrimSpace(m.agentForm.model),
		ThoughtLevel: strings.TrimSpace(m.agentForm.thoughtLevel),
		Prompt:       strings.TrimSpace(m.agentForm.prompt),
		Tools:        m.agentForm.toolsOf(),
	}
	if input.Model == "" {
		input.ThoughtLevel = ""
	}
	m.mu.Lock()
	m.agentFormBusy = true
	m.agentFormErr = ""
	m.mu.Unlock()
	go func() {
		var err error
		if editing != "" {
			_, err = server.Connection().UpdateAgentDefinition(context.Background(), workspace, editing, input)
		} else {
			_, err = server.Connection().CreateAgentDefinition(context.Background(), workspace, input)
		}
		m.onMain(func() {
			m.mu.Lock()
			m.agentFormBusy = false
			if err != nil {
				m.agentFormErr = err.Error()
				m.mu.Unlock()
				return
			}
			m.agentFormOpen = false
			delete(m.agentTried, workspace)
			m.mu.Unlock()
		})
	}()
}

// submitAgentDelete deletes the profile's file. It runs off the UI thread.
func (m *Mobile) submitAgentDelete(server *clientcore.ServerCore, workspace, id string) {
	m.mu.Lock()
	busy := m.agentDeleteBusy
	m.mu.Unlock()
	if busy {
		return
	}
	m.mu.Lock()
	m.agentDeleteBusy = true
	m.mu.Unlock()
	go func() {
		err := server.Connection().DeleteAgentDefinition(context.Background(), workspace, id)
		m.onMain(func() {
			m.mu.Lock()
			m.agentDeleteBusy = false
			if err != nil {
				m.agentErr = err.Error()
				m.mu.Unlock()
				return
			}
			// A delete from the form view closes it too: the profile is gone.
			m.agentDeleteOpen = false
			m.agentDeleteID = ""
			m.agentFormOpen = false
			m.agentFormEdit = ""
			delete(m.agentTried, workspace)
			m.mu.Unlock()
		})
	}()
}
