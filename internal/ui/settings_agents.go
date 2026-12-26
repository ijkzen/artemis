// The Agents settings page: the workspace's resolved agent profiles grouped by
// how they are used — primary agents (main conversation) and subagents (spawned
// through the subagent tool; `all` appears in both groups, matching OpenCode V2).
// Source (built-in / user / project / config) is a per-row badge, and each row's
// tools count badge is a disclosure expanding the runtime's advertised tool
// list with an animation. User agent files remain editable in place.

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

// agentView is one resolved agent profile's listing state, the wire entry the
// page groups and renders.
type agentView struct {
	id             string
	name           string
	description    string
	model          string
	mode           string
	thoughtLevel   string
	prompt         string
	tools          []string
	denyTools      []string
	effectiveTools []string
	allTools       bool
	summarySet     bool
	toolAccess     map[string]string
	builtin        bool
	scope          string
	source         string
	path           string
	enabled        bool
}

// editable reports whether the profile is a global agent definition file the
// page may edit, toggle, or delete.
func (a agentView) editable() bool {
	return a.source == "file" && a.scope == "global"
}

// overrideable reports whether the profile's model and thought level are
// overridden in place: a built-in or inline configuration profile, whose
// values live in the global configuration rather than a file.
func (a agentView) overrideable() bool {
	return !a.editable() && a.scope == "global" &&
		(a.source == "builtin" || a.source == "config")
}

// matches reports whether the profile answers the search query, by the same
// fields the reference's haystack carries plus the effective tool names.
func (a agentView) matches(query string) bool {
	normalized := strings.ToLower(strings.TrimSpace(query))
	if normalized == "" {
		return true
	}
	parts := []string{a.name, a.description, a.model, a.thoughtLevel, a.scope, a.source, a.path}
	parts = append(parts, a.tools...)
	parts = append(parts, a.denyTools...)
	parts = append(parts, a.effectiveTools...)
	return strings.Contains(strings.ToLower(strings.Join(parts, " ")), normalized)
}

// agentGroups is the page's two usage groups, in their fixed order. A `mode:
// all` profile belongs to both, as in OpenCode V2's selectors.
type agentGroups struct {
	primary  []agentView
	subagent []agentView
}

// groupAgents splits the listing into primary and subagent usage groups
// filtered by the search query.
func groupAgents(items []agentView, query string) agentGroups {
	var groups agentGroups
	for _, agent := range items {
		if !agent.matches(query) {
			continue
		}
		if clientui.AgentInGroup(agent.mode, clientui.AgentGroupPrimary) {
			groups.primary = append(groups.primary, agent)
		}
		if clientui.AgentInGroup(agent.mode, clientui.AgentGroupSubagent) {
			groups.subagent = append(groups.subagent, agent)
		}
	}
	return groups
}

// agentBadgeLabel renders one badge pill's text, the row's quiet chips: a
// rounded surface pill with a hairline ring (the reference's AgentBadge).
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
// invalid draft never leaves the dialog.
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

// agentEditForm is the form view's fields, owned by the UI thread. The tools
// section is the reference's mode switch: all of them, or the grid's checks
// plus the names the file carried that the grid does not list.
type agentEditForm struct {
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

// valid reports whether the draft may leave the dialog, by the server's name
// rules.
func (f agentEditForm) valid() bool {
	return len(f.name) >= 3 && len(f.name) <= 50 && agentNamePattern.MatchString(f.name) &&
		strings.TrimSpace(f.description) != "" && strings.TrimSpace(f.prompt) != ""
}

// toolsOf renders the draft's tools field: nil in the all-tools mode, and
// otherwise the checked grid names plus the preserved ones.
func (f agentEditForm) toolsOf() []string {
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
	// Top bar: total count on the left; refresh, search, and create on the right
	// so create and refresh stay available regardless of group contents.
	groups := groupAgents(list, d.agentQuery)
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
		ui.Text(c, msg(c, "settings.agents.count", map[string]any{"count": len(list)})).
			FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted)
		ui.Spacer(c)
		refresh := ui.ButtonBase(c.Key("agents-refresh")).
			Width(clientui.IconControlSize).Height(clientui.IconControlSize).Radius(6).Center().
			Label(msg(c, "settings.agents.refresh", nil))
		refresh.Children(func() { ui.Icon(c, icons.RefreshCw).FontSize(14).TextColor(t.TextMuted) })
		if refresh.Clicked() {
			d.mu.Lock()
			delete(d.agentTried, workspace)
			d.mu.Unlock()
		}
		clientui.SearchField(c, clientui.SearchFieldOptions{
			Key:   "agents-search",
			Query: &d.agentQuery,
			Label: msg(c, "settings.agents.search", nil),
		}).Width(256)
		newAgent := ui.PrimaryButton(c, msg(c, "settings.agents.new", nil))
		if newAgent.Clicked() {
			d.openAgentForm("")
		}
		d.jumpScroll(newAgent, "agents.new")
	})
	d.agentDefaultsCard(c, workspace)
	if len(groups.primary) > 0 {
		d.agentGroupCard(c, msg(c, "settings.agents.groupPrimary", nil),
			msg(c, "settings.agents.groupPrimaryHint", nil), clientui.AgentGroupPrimary, groups.primary)
	}
	if len(groups.subagent) > 0 {
		d.agentGroupCard(c, msg(c, "settings.agents.groupSubagent", nil),
			msg(c, "settings.agents.groupSubagentHint", nil), clientui.AgentGroupSubagent, groups.subagent)
	}
	if len(groups.primary) == 0 && len(groups.subagent) == 0 {
		ui.Column(c).FillWidth().Padding(24, 16).Children(func() {
			ui.Text(c, msg(c, "settings.agents.noMatches", nil)).FontSize(12).TextColor(t.TextMuted)
		})
	}
	if !tried {
		d.refreshAgents(server, workspace)
	}
}

// agentDefaultsCard is the page's defaults card, above the usage groups: the
// agent a new session runs and the model a turn falls back to. Both are the
// server's global config, written the moment a choice lands — the controls
// show the choice at once, and a refused write comes back as the card's
// error and resyncs them.
func (d *Desktop) agentDefaultsCard(c *ui.Context, workspace string) {
	t := c.Theme()
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	d.mu.Lock()
	err := d.configDefaultErr
	note := d.configDefaultNote
	shown, fetching := d.configDefaultsRevision, d.configDefaultsFetching
	d.mu.Unlock()
	// An external config change — another client's edit — refetches the
	// open card: the feed's revision moves past the one the shown values
	// were read at. This client's own patches refetch through their action
	// path.
	if revision := server.ConfigRevision(); revision != "" && revision != shown && !fetching {
		d.refreshConfigValues()
	}
	ui.Text(c, msg(c, "settings.agents.defaultsTitle", nil)).Bold().FontSize(12).TextColor(t.TextMuted)
	clientui.SettingsCard(c, func() {
		agentRow := clientui.SettingsRow(c, msg(c, "settings.agents.defaultAgent", nil), clientui.SettingsRowOptions{
			Description: msg(c, "settings.agents.defaultAgentHint", nil),
			Highlight:   d.jumpActive("agents.defaultAgent"),
			Control: func() {
				ref := d.agentMenuRef("agents-default-agent")
				// The select names the agent a new session will run, as the
				// composer's picker does: the config's default, else Build.
				current := clientui.ResolveAgentSelection("", d.configDefaultAgent)
				items := d.defaultAgentItems(workspace, current)
				clientui.SettingsSelectLabeled(c, clientui.SettingsSelectOptions{
					Key: "agents-default-agent", Open: &ref.v, Width: clientui.SettingsSelectWidth,
					Value: current, Items: items,
					TriggerLabel: msg(c, "settings.agents.defaultAgentOption", map[string]any{
						"value": selectItemLabel(items, current),
					}),
					OnPick: func(choice string) {
						d.configDefaultAgent = choice
						d.patchConfigDefaults(server, clientkit.ConfigPatchValues{DefaultAgent: &choice})
					},
				})
			},
		})
		d.jumpScroll(agentRow, "agents.defaultAgent")
		modelRow := clientui.SettingsRow(c, msg(c, "settings.agents.defaultModel", nil), clientui.SettingsRowOptions{
			TopDivider:  true,
			Description: msg(c, "settings.agents.defaultModelHint", nil),
			Highlight:   d.jumpActive("agents.defaultModel"),
			Control: func() {
				d.desktopAgentModelPicker(c, settingsModelPickerSpec{
					key:        "agents-default-model-picker",
					stateKey:   "default",
					clearLabel: msg(c, "settings.agents.defaultModelAuto", nil),
					triggerKey: "settings.agents.defaultModelPicker",
					panelKey:   "settings.agents.defaultModelPanel",
				},
					func() (string, string) {
						base, variant := "", ""
						if d.configDefaultModel != "" {
							base, variant = clientcore.SplitModelReference(d.configDefaultModel)
						}
						return base, variant
					},
					func(model, thought string) {
						reference := ""
						if model != "" {
							reference = clientui.PairModelReference(model, thought)
						}
						d.configDefaultModel = reference
						d.patchConfigDefaults(server, clientkit.ConfigPatchValues{Model: &reference})
					})
			},
		})
		d.jumpScroll(modelRow, "agents.defaultModel")
	})
	// A fixed-height status slot: the write's result arrives off-thread, and
	// its line must never move the controls under the pointer.
	ui.Column(c).Height(t.Space(7)).FillWidth().Children(func() {
		if err != "" {
			settingsError(c, err)
		} else if note != "" {
			settingsSuccess(c, note)
		}
	})
}

// defaultAgentItems lists the agents a new session may start on: the enabled
// primary profiles, never filtered by the page's search. A configured default
// missing from that set — a disabled or unknown profile — stays listed by its
// ID so the select never shows a value it cannot re-choose.
func (d *Desktop) defaultAgentItems(workspace, current string) []clientui.SettingsSelectItem {
	d.mu.Lock()
	defer d.mu.Unlock()
	items := make([]clientui.SettingsSelectItem, 0, 4)
	listed := map[string]bool{}
	for _, agent := range d.agentList[workspace] {
		if !agent.enabled || !clientui.AgentInGroup(agent.mode, clientui.AgentGroupPrimary) {
			continue
		}
		listed[agent.id] = true
		items = append(items, clientui.SettingsSelectItem{Value: agent.id, Label: agent.name})
	}
	if current != "" && !listed[current] {
		items = append(items, clientui.SettingsSelectItem{Value: current, Label: current})
	}
	return items
}

// selectItemLabel is the value's label among the items, the value itself
// when no item carries it — the select's own rule.
func selectItemLabel(items []clientui.SettingsSelectItem, value string) string {
	for _, item := range items {
		if item.Value == value {
			if item.Label != "" {
				return item.Label
			}
			return item.Value
		}
	}
	return value
}

// patchConfigDefaults writes one session default to the server's global
// config off-thread. The write counts as issued until it returns, which is
// what keeps a config read that left in between from applying. The outcome
// lands under the shell's lock as the card's note or error, and either way
// refetches the values the composer and the card read — a read that now
// postdates the write — so a refused write rolls the controls back.
func (d *Desktop) patchConfigDefaults(server *clientcore.ServerCore, values clientkit.ConfigPatchValues) {
	d.mu.Lock()
	d.configDefaultErr = ""
	d.configDefaultNote = ""
	d.configDefaultWrites++
	d.mu.Unlock()
	go func() {
		_, err := server.Connection().PatchConfigValues(context.Background(), values)
		d.onMain(func() {
			d.mu.Lock()
			d.configDefaultSettled++
			if err != nil {
				d.configDefaultErr = err.Error()
			} else {
				d.configDefaultNote = msgNow("settings.agents.defaultsApplied", nil)
			}
			d.mu.Unlock()
			d.refreshConfigValues()
		})
	}()
}

// agentGroupCard renders one usage group's titled card with its usage hint.
func (d *Desktop) agentGroupCard(c *ui.Context, title, hint, groupID string, items []agentView) {
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
			ui.Text(c, title).Bold().FontSize(12).TextColor(t.TextMuted)
			ui.Text(c, msg(c, "settings.agents.itemsCount", map[string]any{"count": len(items)})).
				FontSize(12).TextColor(t.TextMuted)
		})
		ui.Text(c, hint).FontSize(12).TextColor(t.TextMuted)
	})
	if len(items) == 0 {
		return
	}
	clientui.SettingsListCard(c, func() {
		for i, agent := range items {
			agent := agent
			clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
				d.agentRow(c, groupID, title, agent)
			})
		}
	})
}

// agentRow renders one profile: name, source/state badges, and actions on the
// first line; the description below; and the clickable tools count disclosure
// with its animated expandable tool list at the bottom of the row.
func (d *Desktop) agentRow(c *ui.Context, groupID, groupTitle string, agent agentView) {
	t := c.Theme()
	server, _, ok := d.activeServer()
	workspace, hasWorkspace := "", false
	if ok {
		workspace, hasWorkspace = d.settingsWorkspaceString(server)
	}
	editable := agent.editable() && ok && hasWorkspace
	summaryLabel := d.agentToolsLabel(c, agent)
	toolsToggleLabel := msg(c, "settings.agents.rowToolsToggle", map[string]any{
		"agent": agent.name, "group": groupTitle, "summary": summaryLabel,
	})
	var tools ui.CollapsibleParts
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, agent.name).Grow(1).FontSize(clientui.SettingsIntroSize)
			if !agent.enabled {
				agentBadge(c, msg(c, "settings.providers.disabled", nil))
			}
			agentBadge(c, d.agentSourceBadgeText(c, agent))
			if editable && agent.model != "" {
				agentBadge(c, agent.model)
			}
			if !editable && agent.overrideable() && ok && hasWorkspace {
				d.agentOverridePicker(c, workspace, agent, groupID, groupTitle)
			}
			if editable {
				enabled := agent.enabled
				clientui.Switch(c, &enabled).Label(msg(c, "settings.agents.rowEnable",
					map[string]any{"agent": agent.name, "group": groupTitle}))
				if enabled != agent.enabled {
					d.setAgentEnabled(workspace, agent, enabled)
				}
				editLabel := msg(c, "settings.agents.rowEdit",
					map[string]any{"agent": agent.name, "group": groupTitle})
				if ui.Button(c, msg(c, "settings.agents.edit", nil)).Label(editLabel).Clicked() {
					d.openAgentForm(agent.id)
				}
				deleteLabel := msg(c, "settings.agents.rowDelete",
					map[string]any{"agent": agent.name, "group": groupTitle})
				if ui.Button(c, msg(c, "common.delete", nil)).Label(deleteLabel).Clicked() {
					d.mu.Lock()
					d.agentDeleteOpen = true
					d.agentDeleteID = agent.id
					d.mu.Unlock()
				}
			}
		})
		if agent.description != "" {
			ui.Text(c, agent.description).TextColor(t.TextMuted).FontSize(12).FillWidth()
		}
		openPtr := d.agentToolsOpenPtr(groupID + "/" + agent.id)
		ui.Row(c).FillWidth().Children(func() {
			tools = ui.CollapsibleBase(c, openPtr)
			tools.Trigger.AlignItems(ui.Center).Gap(4).Radius(6).
				Background(t.Surface).BorderWidth(1).BorderColor(t.Border).
				Padding(0, 8).Height(28).Label(toolsToggleLabel)
			tools.Trigger.Children(func() {
				ui.Text(c, summaryLabel).FontSize(12).TextColor(t.TextMuted)
				ui.Icon(c, icons.ChevronRight).FontSize(12).TextColor(t.TextMuted).
					Rotate(90 * tools.Progress())
			})
		})
		if panel := tools.Panel(func() {
			clientui.AgentToolList(c, agent.effectiveTools, agent.toolAccess,
				msg(c, "settings.agents.toolsNone", nil),
				msg(c, "settings.agents.toolAccessAsk", nil),
				msg(c, "settings.agents.toolAccessPartial", nil), 11)
		}); panel != (ui.Element{}) {
			panel.Padding(8, 0)
		}
	})
}

// agentSourceBadgeText names the profile's origin now that groups are by usage.
func (d *Desktop) agentSourceBadgeText(c *ui.Context, agent agentView) string {
	switch {
	case agent.source == "builtin":
		return msg(c, "settings.agents.groupBuiltin", nil)
	case agent.scope == "project":
		return msg(c, "settings.agents.groupProject", nil)
	case agent.source == "file":
		return msg(c, "settings.agents.groupUser", nil)
	default:
		return msg(c, "settings.agents.sourceConfig", nil)
	}
}

func (d *Desktop) agentToolsOpenPtr(key string) *bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.agentToolsOpen == nil {
		d.agentToolsOpen = map[string]*bool{}
	}
	p := d.agentToolsOpen[key]
	if p == nil {
		p = new(bool)
		d.agentToolsOpen[key] = p
	}
	return p
}

// agentToolsLabel is the row's tools count summary: it reflects the runtime's
// advertised tool set from the server rather than the raw allowlist.
func (d *Desktop) agentToolsLabel(c *ui.Context, agent agentView) string {
	kind, count := clientui.ToolsBadgeSummary(agent.summarySet, agent.allTools, agent.effectiveTools, agent.tools)
	switch kind {
	case clientui.ToolsBadgeAll:
		return msg(c, "settings.agents.toolsAll", nil)
	case clientui.ToolsBadgeNone:
		return msg(c, "settings.agents.toolsNone", nil)
	default:
		return msg(c, "settings.agents.toolsCount", map[string]any{"count": count})
	}
}

// openAgentForm opens the edit dialog: blank for a create, prefilled from the
// listing for an edit. It runs on the UI thread.
func (d *Desktop) openAgentForm(id string) {
	form := agentEditForm{toolsAll: true}
	if id != "" {
		server, _, ok := d.activeServer()
		if ok {
			if workspace, has := d.settingsWorkspaceString(server); has {
				d.mu.Lock()
				for _, agent := range d.agentList[workspace] {
					if agent.id == id {
						form = agentEditForm{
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
				d.mu.Unlock()
			}
		}
	}
	if form.toolRefs == nil {
		form.toolRefs = agentToolRefs(form.toolsAll, nil)
	}
	d.agentForm = form
	d.agentFormEdit = id
	d.agentFormOpen = true
	d.mu.Lock()
	d.agentFormErr = ""
	d.mu.Unlock()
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
	// The form is one bordered card, the reference's rounded p-4 block, its
	// required fields marked.
	clientui.SettingsCard(c, func() {
		ui.Column(c).FillWidth().Padding(clientui.SettingsRowInsetY+4, 16).
			Gap(12).Children(func() {
			d.agentField(c, msg(c, "settings.agents.fieldName", nil), true, func() {
				ui.TextInput(c.Key("agent-name"), &d.agentForm.name).
					Label(msg(c, "settings.agents.fieldName", nil)).
					Placeholder(msg(c, "settings.agents.namePlaceholder", nil)).FillWidth()
			})
			d.agentField(c, msg(c, "settings.agents.fieldDescription", nil), true, func() {
				ui.TextInput(c.Key("agent-description"), &d.agentForm.description).
					Label(msg(c, "settings.agents.fieldDescription", nil)).
					Placeholder(msg(c, "settings.agents.descriptionPlaceholder", nil)).FillWidth()
			})
			d.agentField(c, msg(c, "settings.agents.fieldModelThought", nil), false, func() {
				// The form edits one local draft pair; Save still owns the
				// network write. Choosing a model resets its level to default
				// and choosing inherit clears both in the same Apply.
				d.desktopAgentModelPicker(c, settingsModelPickerSpec{
					key: "agent-form-model-picker", stateKey: "form",
				},
					func() (string, string) { return d.agentForm.model, d.agentForm.thoughtLevel },
					func(model, thought string) {
						d.agentForm.model, d.agentForm.thoughtLevel = model, thought
					})
			})
			d.agentField(c, msg(c, "settings.agents.fieldMode", nil), false, func() {
				clientui.SettingsSelect(c, "agent-mode", &d.agentSelectOpen,
					220, d.agentForm.mode, d.agentModeItems(c), func(choice string) {
						d.agentForm.mode = choice
					})
			})
			d.agentToolsSection(c)
			d.agentField(c, msg(c, "settings.agents.fieldPrompt", nil), true, func() {
				prompt := ui.TextAreaBase(c.Key("agent-prompt"), &d.agentForm.prompt).
					Height(200).FillWidth().Radius(8).
					BorderWidth(1).BorderColor(t.Border).Background(t.Background).
					Padding(10, 12).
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
	})
}

// agentField renders a form field: its label, a red star when required, and
// the control four DIPs under it.
func (d *Desktop) agentField(c *ui.Context, label string, required bool, build func()) {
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

// agentModelPickerUI holds one settings model picker's popover flag and
// per-open browse/slider state between frames.
type agentModelPickerUI struct {
	open  bool
	state clientui.ModelPickerState
}

// agentModelPicker returns the addressable picker state for one row or form
// key, allocating it on first use. UI thread only, like agentMenuRef.
func (d *Desktop) agentModelPicker(key string) *agentModelPickerUI {
	if d.agentModelPickers == nil {
		d.agentModelPickers = make(map[string]*agentModelPickerUI)
	}
	p := d.agentModelPickers[key]
	if p == nil {
		p = &agentModelPickerUI{}
		d.agentModelPickers[key] = p
	}
	return p
}

// agentOverridePicker renders one overrideable row's model+thought-level
// trigger, which opens the same picker popup as the composer plus the
// settings-only "inherit default" row. Every choice applies at once. The
// groupID keeps picker identity distinct when a `mode: all` agent appears in
// both usage groups.
func (d *Desktop) agentOverridePicker(c *ui.Context, workspace string, agent agentView, groupID, groupTitle string) {
	d.desktopAgentModelPicker(c, settingsModelPickerSpec{
		key:       "agents-model-" + groupID + "-" + agent.id,
		stateKey:  "row:" + workspace + "/" + groupID + "/" + agent.id,
		agentName: agent.name, groupTitle: groupTitle,
	},
		func() (string, string) {
			// Read the live list entry so optimistic updates and a refetch in
			// the same build feed the chip and check mark.
			d.mu.Lock()
			defer d.mu.Unlock()
			for _, listed := range d.agentList[workspace] {
				if listed.id == agent.id {
					return listed.model, listed.thoughtLevel
				}
			}
			return agent.model, agent.thoughtLevel
		},
		func(model, thought string) {
			d.setAgentOverride(workspace, agent, model, thought)
		})
}

// settingsModelPickerSpec names one settings model picker: its element and
// state keys, the copy that keeps its rows' names apart, and its clear row.
type settingsModelPickerSpec struct {
	key      string
	stateKey string
	// agentName and groupTitle scope a row trigger's accessible label to its
	// profile and group, so two inherit-default rows never share a name; a
	// form or page control leaves both empty.
	agentName, groupTitle string
	// clearLabel names the row that empties the pair; empty uses the agent
	// rows' "inherit default".
	clearLabel string
	// triggerKey formats the trigger's accessible label with {model} and
	// panelKey names the popup; empty uses the agent picker's copy.
	triggerKey, panelKey string
}

// desktopAgentModelPicker builds the shared composer-shaped trigger and popover
// for a settings control: model and thought level travel as one reference
// (`provider/model#variant`, or "" for the clear row). pair supplies the live
// `(model, thoughtLevel)` pair and commit stores one chosen pair.
func (d *Desktop) desktopAgentModelPicker(c *ui.Context, spec settingsModelPickerSpec, pair func() (string, string), commit func(model, thought string)) {
	clearLabel := spec.clearLabel
	if clearLabel == "" {
		clearLabel = msg(c, "settings.agents.modelInherit", nil)
	}
	panelKey := spec.panelKey
	if panelKey == "" {
		panelKey = "settings.agents.modelPanel"
	}
	triggerKey := spec.triggerKey
	if triggerKey == "" {
		triggerKey = "settings.agents.modelPicker"
	}
	picker := d.agentModelPicker(spec.stateKey)
	// Hold the frame's own pair in locals so a model pick and a slider stop
	// in the same popup stay in lockstep before the next frame reads list state.
	curModel, curThought := pair()
	clientui.DesktopModelPicker(c, clientui.DesktopModelPickerOptions{
		Key:   spec.key,
		State: &picker.state,
		Open:  &picker.open,
		Models: func() []clientui.ModelOption {
			return d.agentModelOptions()
		},
		Current: func() string { return clientui.PairModelReference(curModel, curThought) },
		Apply: func(reference string) {
			base, variant := "", ""
			if reference != "" {
				base, variant = clientcore.SplitModelReference(reference)
			}
			curModel, curThought = base, variant
			commit(base, variant)
		},
		ProviderTitle: d.providerTitle,
		EmptyLabel:    clearLabel,
		PanelLabel:    msg(c, panelKey, nil),
		InheritLabel:  clearLabel,
		TriggerLabel: func(label string) string {
			if spec.agentName != "" {
				return msg(c, "settings.agents.rowModelPicker", map[string]any{"agent": spec.agentName, "group": spec.groupTitle, "model": label})
			}
			return msg(c, triggerKey, map[string]any{"model": label})
		},
	})
}

// agentToolsSection is the tools section: the all-or-custom mode and, in the
// custom mode, the grid of the server's core tools with the risky ones
// marked.
func (d *Desktop) agentToolsSection(c *ui.Context) {
	t := c.Theme()
	modeItems := []clientui.SettingsSelectItem{
		{Value: "all", Label: msg(c, "settings.agents.toolsAll", nil)},
		{Value: "custom", Label: msg(c, "settings.agents.toolsModeCustom", nil)},
	}
	mode := "all"
	if !d.agentForm.toolsAll {
		mode = "custom"
	}
	ref := d.agentMenuRef("agent-tools-mode")
	clientui.SettingsSelect(c, "agent-tools-mode", &ref.v, 220, mode, modeItems,
		func(choice string) {
			d.agentForm.toolsAll = choice == "all"
			if !d.agentForm.toolsAll {
				for _, check := range d.agentForm.toolRefs {
					check.v = true
				}
			}
		})
	ui.Row(c).FillWidth().Children(func() {
		ui.Text(c, msg(c, "settings.agents.toolsHint", nil)).FontSize(12).TextColor(t.TextMuted)
	})
	if d.agentForm.toolsAll {
		return
	}
	grid := ui.Column(c).FillWidth().Radius(8).BorderWidth(1).
		BorderColor(t.Border).Background(t.Surface).Padding(4)
	grid.Children(func() {
		for row := 0; row*3 < len(agentToolOptions); row++ {
			start := row * 3
			ui.Row(c.Key("agents-tool-row-" + itoa(row))).FillWidth().Children(func() {
				for i := start; i < start+3 && i < len(agentToolOptions); i++ {
					option := agentToolOptions[i]
					check := d.agentForm.toolRefs[i]
					ui.Column(c.Key("agents-tool-" + option.name)).Width(160).Children(func() {
						ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(4, 8).Children(func() {
							ui.Checkbox(c, &check.v, option.name)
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
func (d *Desktop) agentMenuRef(key string) *boolRef {
	if d.agentRowMenus == nil {
		d.agentRowMenus = map[string]*boolRef{}
	}
	ref := d.agentRowMenus[key]
	if ref == nil {
		ref = &boolRef{}
		d.agentRowMenus[key] = ref
	}
	return ref
}

// agentModelOptions is the model catalog the selects read, the composer
// picker's own list.
func (d *Desktop) agentModelOptions() []clientui.ModelOption {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]clientui.ModelOption(nil), d.models...)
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
	d.mu.Lock()
	open := d.agentDeleteOpen
	busy := d.agentDeleteBusy
	d.mu.Unlock()
	if !open {
		return
	}
	t := c.Theme()
	name := d.agentDeleteID
	panel, dismissed := clientui.Modal(c, "agents-delete", open, func() {
		settingsDialogFrame(c, func() {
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
					d.mu.Lock()
					d.agentDeleteOpen = false
					d.mu.Unlock()
				}
				ui.Spacer(c)
			})
		})
	})
	if dismissed {
		d.mu.Lock()
		d.agentDeleteOpen = false
		d.mu.Unlock()
	}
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
				if item.Tools != nil {
					// Preserve an explicit empty allowlist as non-nil.
					view.tools = append([]string{}, item.Tools...)
				}
				if len(item.DenyTools) > 0 {
					view.denyTools = append([]string(nil), item.DenyTools...)
				}
				view.effectiveTools = append([]string{}, item.EffectiveTools...)
				view.allTools = item.AllTools.Or(false)
				view.summarySet = item.AllTools.Set || item.ToolAccess.Set || item.EffectiveTools != nil
				if access, ok := item.ToolAccess.Get(); ok {
					view.toolAccess = make(map[string]string, len(access))
					for name, level := range access {
						view.toolAccess[name] = string(level)
					}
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

// setAgentOverride writes a built-in or inline profile's model and
// thought-level override at once, the row's optimistic flip, and lets the
// refetch carry the server's truth.
func (d *Desktop) setAgentOverride(workspace string, agent agentView, model, thought string) {
	d.mu.Lock()
	for i, listed := range d.agentList[workspace] {
		if listed.id == agent.id {
			d.agentList[workspace][i].model = model
			d.agentList[workspace][i].thoughtLevel = thought
			break
		}
	}
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	go func() {
		_, err := server.Connection().SetAgentOverride(context.Background(), workspace, agent.id, model, thought)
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
		Name:         strings.TrimSpace(d.agentForm.name),
		Description:  strings.TrimSpace(d.agentForm.description),
		Mode:         d.agentForm.mode,
		Model:        strings.TrimSpace(d.agentForm.model),
		ThoughtLevel: strings.TrimSpace(d.agentForm.thoughtLevel),
		Prompt:       strings.TrimSpace(d.agentForm.prompt),
		Tools:        d.agentForm.toolsOf(),
	}
	if input.Model == "" {
		input.ThoughtLevel = ""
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
