package mobileui

import (
	"context"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The Agents page's defaults card: the agent a new session runs and the model
// a turn falls back to. Both are the server's global config, written the
// moment a choice lands.

// agentDefaultsCard is the defaults card, above the usage groups: the
// default agent as a select over the enabled primary profiles, the default
// model as the shared model + thought-level picker. A choice shows at once
// and a refused write comes back as the card's error, which resyncs the
// controls with the server.
func (m *Mobile) agentDefaultsCard(c *ui.Context, workspace string) {
	t := c.Theme()
	server, serverID, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	err := m.configDefaultErr
	note := m.configDefaultNote
	shown, fetching := m.composerConfig[serverID].revision, m.configValuesFetching
	m.mu.Unlock()
	// An external config change — another client's edit — refetches the
	// open card: the feed's revision moves past the one the shown values
	// were read at. This client's own patches refetch through their action
	// path.
	if revision := server.ConfigRevision(); revision != "" && revision != shown && !fetching {
		m.refreshConfigValues()
	}
	defaults := m.composerDefaults()
	ui.Text(c, msg(c, "settings.agents.defaultsTitle", nil)).FontWeight(600).FontSize(13).TextColor(t.TextMuted)
	clientui.SettingsListCard(c, func() {
		clientui.SettingsListRow(c, clientui.SettingsListRowOptions{}, func() {
			m.settingsJumpBlock(c, "agents.defaultAgent", func(c *ui.Context) {
				// The select names the agent a new session will run, as the
				// composer's picker does: the config's default, else Build.
				m.defaultAgentField(c, workspace, clientui.ResolveAgentSelection("", defaults.defaultAgent))
			})
		})
		clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: true}, func() {
			m.settingsJumpBlock(c, "agents.defaultModel", func(c *ui.Context) {
				m.defaultModelField(c, defaults.defaultModel)
			})
		})
	})
	if err != "" {
		ui.Text(c, err).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
	} else if note != "" {
		ui.Text(c, note).TextColor(t.TextMuted).FontSize(13)
	}
}

// defaultAgentField is the default agent row: its label, hint, and the
// touch select over the agents a new session may start on.
func (m *Mobile) defaultAgentField(c *ui.Context, workspace, current string) {
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Text(c, msg(c, "settings.agents.defaultAgent", nil)).FontWeight(600)
		ui.Text(c, msg(c, "settings.agents.defaultAgentHint", nil)).TextColor(t.TextMuted).FontSize(13)
		items := m.defaultAgentItems(workspace, current)
		label := current
		for _, item := range items {
			if item.Value == current {
				label = item.Label
			}
		}
		clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
			Key: "agents-default-agent", Open: &m.agentsDefaultAgentSelectOpen,
			Value: current, Items: items,
			TriggerLabel: msg(c, "settings.agents.defaultAgentOption", map[string]any{"value": label}),
			OnPick: func(choice string) {
				m.setConfigDefault(func(d *composerConfigDefaults) { d.defaultAgent = choice })
				m.patchConfigDefaults(clientkit.ConfigPatchValues{DefaultAgent: &choice})
			},
		})
	})
}

// defaultModelField is the default model row: its label, hint, and the
// shared model + thought-level picker, whose clear row leaves the choice to
// the server's catalog.
func (m *Mobile) defaultModelField(c *ui.Context, current string) {
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Text(c, msg(c, "settings.agents.defaultModel", nil)).FontWeight(600)
		ui.Text(c, msg(c, "settings.agents.defaultModelHint", nil)).TextColor(t.TextMuted).FontSize(13)
		m.mobileAgentModelPicker(c, settingsModelPickerSpec{
			key:        "agents-default-model-picker",
			stateKey:   "default",
			clearLabel: msg(c, "settings.agents.defaultModelAuto", nil),
			triggerKey: "settings.agents.defaultModelPicker",
			panelKey:   "settings.agents.defaultModelPanel",
		},
			func() (string, string) {
				base, variant := "", ""
				if current != "" {
					base, variant = clientcore.SplitModelReference(current)
				}
				return base, variant
			},
			func(model, thought string) {
				reference := ""
				if model != "" {
					reference = clientui.PairModelReference(model, thought)
				}
				m.setConfigDefault(func(d *composerConfigDefaults) { d.defaultModel = reference })
				m.patchConfigDefaults(clientkit.ConfigPatchValues{Model: &reference})
			})
	})
}

// defaultAgentItems lists the agents a new session may start on: the enabled
// primary profiles, never filtered by the page's search. A configured default
// missing from that set — a disabled or unknown profile — stays listed by its
// ID so the select never shows a value it cannot re-choose.
func (m *Mobile) defaultAgentItems(workspace, current string) []clientui.SettingsSelectItem {
	m.mu.Lock()
	defer m.mu.Unlock()
	items := make([]clientui.SettingsSelectItem, 0, 4)
	listed := map[string]bool{}
	for _, agent := range m.agentList[workspace] {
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

// setConfigDefault writes one default into the active server's composer
// defaults, so the control shows a choice before the server's refetch lands.
func (m *Mobile) setConfigDefault(mutate func(d *composerConfigDefaults)) {
	_, serverID, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	if m.composerConfig == nil {
		m.composerConfig = map[string]composerConfigDefaults{}
	}
	defaults := m.composerConfig[serverID]
	mutate(&defaults)
	m.composerConfig[serverID] = defaults
	m.mu.Unlock()
}

// patchConfigDefaults writes one session default to the server's global
// config off-thread. The write counts as issued until it returns, which is
// what keeps a config read that left in between from applying. The outcome
// lands under the shell's lock as the card's note or error, and either way
// refetches the values the composer and the card read — a read that now
// postdates the write — so a refused write rolls the controls back.
func (m *Mobile) patchConfigDefaults(values clientkit.ConfigPatchValues) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	m.configDefaultErr = ""
	m.configDefaultNote = ""
	m.configDefaultWrites++
	m.mu.Unlock()
	go func() {
		_, err := server.Connection().PatchConfigValues(context.Background(), values)
		m.onMain(func() {
			m.mu.Lock()
			m.configDefaultSettled++
			if err != nil {
				m.configDefaultErr = err.Error()
			} else {
				m.configDefaultNote = msgNow("settings.agents.defaultsApplied", nil)
			}
			m.mu.Unlock()
			m.refreshConfigValues()
		})
	}()
}
