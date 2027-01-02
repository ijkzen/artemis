package mobileui

import (
	"context"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The Agents page's defaults card: the model a turn falls back to. It is
// the server's global config, written the moment a choice lands. New
// sessions always start on Build, so there is no
// default agent row.

// agentDefaultsCard is the defaults card, above the usage groups: the
// default model as the shared model + thought-level picker. A choice shows
// at once and a refused write comes back as the card's error, which resyncs
// the controls with the server.
func (m *Mobile) agentDefaultsCard(c *ui.Context) {
	t := c.Theme()
	server, serverID, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	err := m.configDefaultErr
	note := m.configDefaultNote
	shown, fetching := m.composerConfig[serverID].revision, m.configValuesFetching
	fetchedStamp := m.configValuesFetchedStamp
	m.mu.Unlock()
	// An external config change refetches the open card on a live revision
	// change and after a feed reconnect whose ConfigStamp moved (missed
	// transient config.updated events during a gap are covered).
	revision := server.ConfigRevision()
	if !fetching && ((revision != "" && revision != shown) || fetchedStamp != server.ConfigStamp()) {
		m.refreshConfigValues()
	}
	defaults := m.composerDefaults()
	ui.Text(c, msg(c, "settings.agents.defaultsTitle", nil)).FontWeight(600).FontSize(13).TextColor(t.TextMuted)
	clientui.SettingsListCard(c, func() {
		clientui.SettingsListRow(c, clientui.SettingsListRowOptions{}, func() {
			m.settingsJumpBlock(c, "agents.defaultModel", func(c *ui.Context) {
				m.defaultModelField(c, defaults.defaultModel)
			})
		})
		clientui.SettingsListRow(c, clientui.SettingsListRowOptions{}, func() {
			ui.Row(c.Key("mobile-prompt-prediction-row")).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, msg(c, "settings.agents.promptPrediction", nil)).Grow(1).FontSize(15)
				promptPrediction := true
				if defaults.promptPrediction != nil {
					promptPrediction = *defaults.promptPrediction
				}
				on := promptPrediction
				clientui.Switch(c.Key("settings-prompt-prediction-switch"), &on).
					Label(msg(c, "settings.agents.promptPrediction", nil))
				if on != promptPrediction {
					m.setConfigDefault(func(d *composerConfigDefaults) { v := on; d.promptPrediction = &v })
					m.patchConfigDefaults(clientkit.ConfigPatchValues{PromptPrediction: &on})
				}
			})
		})
	})
	if err != "" {
		ui.Text(c, err).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
	} else if note != "" {
		ui.Text(c, note).TextColor(t.TextMuted).FontSize(13)
	}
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
