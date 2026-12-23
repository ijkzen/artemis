package mobileui

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The Config page: the redacted resolution's diagnostics and sources, and
// the narrow global allowlist. Every editable field saves itself — leaving
// the field patches the value, the reference's commit gesture; the page
// carries no Apply button.

// mobileConfigForm are the Config page's editable fields, owned by the UI
// thread. The zero form starts with the resolution's own values as
// placeholders.
type mobileConfigForm struct {
	model            string
	defaultAgent     string
	channel          string
	defaultTimeoutMs string
	maxTimeoutMs     string
}

// configSettingsPage is the Config category's page.
func (m *Mobile) configSettingsPage(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("settings-config")).Fill().Background(t.Background).Children(func() {
		m.settingsPageBar(c, "config", nil)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.settingsIntro(c, "config")
				m.configBody(c)
			})
		})
	})
}

// configBody is the page's blocks, under the page frame.
func (m *Mobile) configBody(c *ui.Context) {
	t := c.Theme()
	server, _, ok := m.activeServer()
	if !ok {
		ui.Text(c, msg(c, "settings.servers.none", nil)).TextColor(t.TextMuted)
		return
	}
	m.mu.Lock()
	configErr := m.configErr
	note := m.configNote
	tried := m.configTried[server.ID()]
	doc := m.configDoc
	m.mu.Unlock()
	if configErr != "" {
		ui.Text(c, configErr).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
	}
	if note != "" {
		ui.Text(c, note).TextColor(t.TextMuted).FontSize(13)
	}
	if !tried {
		m.refreshConfig(server)
	}
	if doc == nil {
		ui.Text(c, "…").TextColor(t.TextMuted)
		return
	}
	if revision := server.ConfigRevision(); revision != "" && revision != doc.revision && m.settingsFocus == "" {
		// An external config change — another client's edit — refetches the
		// open page; this client's own patches refetch through their action
		// paths, and a focused field keeps its draft.
		m.refreshConfig(server)
	}
	m.mu.Lock()
	reset := m.configReset
	m.configReset = false
	m.mu.Unlock()
	if reset {
		m.resetConfigForm()
	}

	// The resolution's identity: the revision, the scope, and the source
	// count the answer names.
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		m.settingsValueRow(c, msg(c, "settings.config.revision", nil), doc.revision)
		m.settingsValueRow(c, msg(c, "settings.config.scope", nil), doc.scope)
		m.settingsValueRow(c, msg(c, "settings.config.sourcesLabel", nil), itoa(doc.sources))
	})

	if len(doc.diagnostics) == 0 {
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			m.settingsValueRow(c, msg(c, "settings.config.diagnostics", nil),
				msg(c, "settings.config.diagnosticsNone", nil))
		})
	} else {
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			ui.Text(c, msg(c, "settings.config.diagnostics", nil)).FontSize(13).TextColor(t.TextMuted)
			for i, diagnostic := range doc.diagnostics {
				i, diagnostic := i, diagnostic
				ui.Row(c.Key("diag-" + itoa(i))).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, diagnostic.severity).FontSize(13).
						TextColor(diagnosticColor(t, diagnostic.severity))
					ui.Text(c, diagnostic.code).FontSize(13)
					ui.Text(c, diagnostic.message).FontSize(13).TextColor(t.TextMuted)
				})
			}
		})
	}

	// The narrow allowlist: the model, the default agent, the channel, and
	// the shell timeouts, each field its own save.
	m.settingsJumpField(c, "config.model", msg(c, "settings.config.model", nil), func() {
		ui.Text(c, msg(c, "settings.config.allowlist", nil)).TextColor(t.TextMuted).FontSize(13)
		input := ui.TextInput(c.Key("cfg-model"), &m.configForm.model).
			Label(msg(c, "settings.config.model", nil)).Placeholder(doc.model).FillWidth()
		lost := m.settingsFieldLostFocus("cfg-model", input.Focused())
		if input.Submitted() || lost {
			m.patchConfigField(server, doc, func(text string) clientkit.ConfigPatchValues {
				return clientkit.ConfigPatchValues{Model: &text}
			}, strings.TrimSpace(m.configForm.model), doc.model)
		}
	})
	m.settingsJumpField(c, "config.defaultAgent", msg(c, "settings.config.defaultAgent", nil), func() {
		input := ui.TextInput(c.Key("cfg-agent"), &m.configForm.defaultAgent).
			Label(msg(c, "settings.config.defaultAgent", nil)).Placeholder(doc.defaultAgent).FillWidth()
		lost := m.settingsFieldLostFocus("cfg-agent", input.Focused())
		if input.Submitted() || lost {
			m.patchConfigField(server, doc, func(text string) clientkit.ConfigPatchValues {
				return clientkit.ConfigPatchValues{DefaultAgent: &text}
			}, strings.TrimSpace(m.configForm.defaultAgent), doc.defaultAgent)
		}
	})
	m.settingsJumpField(c, "config.channel", msg(c, "settings.config.updateChannel", nil), func() {
		channelItems := []clientui.SettingsSelectItem{
			{Value: "stable", Label: msg(c, "settings.config.channelStable", nil)},
			{Value: "beta", Label: msg(c, "settings.config.channelBeta", nil)},
		}
		clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
			Key: "cfg-channel", Open: &m.configChannelSelectOpen,
			Value: m.configForm.channel, Items: channelItems,
			OnPick: func(choice string) {
				m.configForm.channel = choice
				if doc != nil && choice != doc.channel {
					m.patchConfigValues(server, clientkit.ConfigPatchValues{UpdateChannel: &choice})
				}
			},
		})
	})
	m.settingsJumpField(c, "config.defaultTimeout", msg(c, "settings.config.defaultTimeout", nil), func() {
		ui.Text(c, msg(c, "settings.config.shellTimeouts", nil)).TextColor(t.TextMuted).FontSize(13)
		input := ui.TextInput(c.Key("cfg-timeout-default"), &m.configForm.defaultTimeoutMs).
			Label(msg(c, "settings.config.defaultTimeout", nil)).FillWidth()
		lost := m.settingsFieldLostFocus("cfg-timeout-default", input.Focused())
		if input.Submitted() || lost {
			m.patchConfigTimeout(server, doc, true, m.configForm.defaultTimeoutMs, doc.defaultTimeoutMs)
		}
	})
	m.settingsJumpField(c, "config.maxTimeout", msg(c, "settings.config.maxTimeout", nil), func() {
		input := ui.TextInput(c.Key("cfg-timeout-max"), &m.configForm.maxTimeoutMs).
			Label(msg(c, "settings.config.maxTimeout", nil)).FillWidth()
		lost := m.settingsFieldLostFocus("cfg-timeout-max", input.Focused())
		if input.Submitted() || lost {
			m.patchConfigTimeout(server, doc, false, m.configForm.maxTimeoutMs, doc.maxTimeoutMs)
		}
	})
}

// resetConfigForm rebinds the Config page's form from the fetched
// resolution. It runs on the UI thread only: the worker that fetched the
// resolution leaves configReset set, and the view applies it before the
// fields bind.
func (m *Mobile) resetConfigForm() {
	m.mu.Lock()
	doc := m.configDoc
	m.mu.Unlock()
	if doc == nil {
		return
	}
	form := mobileConfigForm{
		model:            doc.model,
		defaultAgent:     doc.defaultAgent,
		channel:          "stable",
		defaultTimeoutMs: strconv.FormatInt(doc.defaultTimeoutMs, 10),
		maxTimeoutMs:     strconv.FormatInt(doc.maxTimeoutMs, 10),
	}
	if doc.channel != "" {
		form.channel = doc.channel
	}
	m.configForm = form
}

// patchConfigField patches one allowlist text value when the field commits:
// a changed, non-empty value only, the reference's draft-row rule.
func (m *Mobile) patchConfigField(server *clientcore.ServerCore, doc *mobileConfigView,
	values func(string) clientkit.ConfigPatchValues, text, current string) {
	if text == "" || text == current || doc == nil {
		return
	}
	m.patchConfigValues(server, values(text))
}

// patchConfigTimeout patches one shell timeout when its field commits; a
// value that does not parse never leaves the field.
func (m *Mobile) patchConfigTimeout(server *clientcore.ServerCore, doc *mobileConfigView, defaultOne bool, text string, current int64) {
	if doc == nil {
		return
	}
	value, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	if err != nil || value == current {
		return
	}
	values := clientkit.ConfigPatchValues{}
	if defaultOne {
		values.DefaultTimeoutMs = &value
	} else {
		values.MaxTimeoutMs = &value
	}
	m.patchConfigValues(server, values)
}

// diagnosticColor maps a severity to its color.
func diagnosticColor(t *ui.Theme, severity string) ui.Color {
	switch severity {
	case "error":
		return t.Danger
	case "warning":
		return t.Warning
	}
	return t.TextMuted
}
