package mobileui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The Permissions page: the workspace's saved rules with their deletion —
// deleting a saved rule is how it is revoked. The desktop's inline edit
// keeps its shape: the resource is the only editable field, and the save
// patches it, the page's other edits' commit gesture.

// mobileRuleRow is one saved rule for the page.
type mobileRuleRow struct {
	id       clientcore.ID
	action   string
	resource string
}

// permissionsSettingsPage is the Permissions category's page.
func (m *Mobile) permissionsSettingsPage(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("settings-permissions")).Fill().Background(t.Background).Children(func() {
		m.settingsPageBar(c, "permissions", nil)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.settingsIntro(c, "permissions")
				m.rulesCard(c)
			})
		})
	})
}

// rulesCard is the saved rules' list: the count, then each rule with its
// edit and revoke.
func (m *Mobile) rulesCard(c *ui.Context) {
	t := c.Theme()
	server, _, ok := m.activeServer()
	if !ok {
		ui.Text(c, msg(c, "settings.servers.none", nil)).TextColor(t.TextMuted)
		return
	}
	workspace, hasWorkspace := m.settingsWorkspace(server)
	if !hasWorkspace {
		ui.Text(c, msg(c, "settings.servers.none", nil)).TextColor(t.TextMuted)
		return
	}
	m.mu.Lock()
	rules := m.rules
	rulesErr := m.rulesErr
	tried := m.rulesTried[server.ID()]
	m.mu.Unlock()
	if rulesErr != "" {
		ui.Text(c, rulesErr).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
	}
	ui.Column(c).Gap(8).FillWidth().Children(func() {
		ui.Text(c, msg(c, "settings.permissions.count", map[string]any{"count": len(rules)})).
			TextColor(t.TextMuted).FontSize(13)
		for _, rule := range rules {
			rule := rule
			m.ruleRow(c, server, workspace, rule)
		}
		if len(rules) == 0 && rulesErr == "" {
			ui.Text(c, msg(c, "settings.permissions.none", nil)).TextColor(t.TextMuted).FontSize(13)
		}
	})
	if !tried {
		m.refreshRules(server, workspace)
	}
}

// ruleRow is one saved rule: the action and its resource, with the edit
// and revoke actions; the edit swaps the row for the resource's field.
func (m *Mobile) ruleRow(c *ui.Context, server *clientcore.ServerCore, workspace string, rule mobileRuleRow) {
	t := c.Theme()
	editLabel := msg(c, "settings.permissions.edit", nil)
	deleteLabel := msg(c, "settings.permissions.delete", nil)
	m.mu.Lock()
	editing := rule.id == m.ruleEditID
	business := m.ruleEditBusy
	m.mu.Unlock()
	if editing {
		ui.Column(c.Key("rule-edit-" + string(rule.id))).FillWidth().Gap(8).Children(func() {
			ui.Text(c, rule.action).FontWeight(600).FontSize(13)
			ui.TextInput(c.Key("rule-edit-resource"), &m.ruleEditDraft).
				Label(msg(c, "settings.permissions.resource", nil)).FillWidth()
			ui.Row(c).Gap(8).Children(func() {
				if ui.Button(c, msg(c, "common.save", nil)).
					Disabled(strings.TrimSpace(m.ruleEditDraft) == "" || business).Clicked() {
					m.updateSavedRule(server, workspace, rule.id)
				}
				if ui.Button(c, msg(c, "common.cancel", nil)).Height(44).Padding(0, 12).Clicked() {
					m.mu.Lock()
					m.ruleEditID = ""
					m.mu.Unlock()
				}
				ui.Spacer(c)
			})
		})
		return
	}
	ui.Row(c.Key("rule-" + string(rule.id))).FillWidth().MinHeight(44).Gap(8).
		AlignItems(ui.Center).Children(func() {
		ui.Column(c).Grow(1).Basis(0).Gap(2).Children(func() {
			ui.Text(c, rule.action).FontWeight(600).FontSize(14).SingleLine()
			ui.Text(c, rule.resource).FontSize(13).TextColor(t.TextMuted).SingleLine()
		})
		if !business {
			if clientui.QuietIcon(c, "rule-edit-"+string(rule.id), editLabel, editLabel, icons.Pencil,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.mu.Lock()
				m.ruleEditID = rule.id
				m.ruleEditDraft = rule.resource
				m.mu.Unlock()
			}
			if clientui.QuietIcon(c, "rule-delete-"+string(rule.id), deleteLabel, deleteLabel, icons.Trash,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.deleteSavedRule(server, workspace, string(rule.id))
			}
		}
	})
}

// refreshRules fetches the workspace's saved rules once per server.
func (m *Mobile) refreshRules(server *clientcore.ServerCore, workspace string) {
	serverID := server.ID()
	m.mu.Lock()
	if m.rulesTried == nil {
		m.rulesTried = map[string]bool{}
	}
	m.rulesTried[serverID] = true
	m.mu.Unlock()
	go func() {
		list, err := server.Connection().SavedRules(context.Background(), workspace)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if err != nil {
				m.rulesErr = err.Error()
				delete(m.rulesTried, serverID)
				return
			}
			m.rulesErr = ""
			rows := make([]mobileRuleRow, 0, len(list.Items))
			for _, rule := range list.Items {
				rows = append(rows, mobileRuleRow{
					id:       rule.ID,
					action:   string(rule.Action),
					resource: rule.Resource,
				})
			}
			m.rules = rows
		})
	}()
}

// deleteSavedRule revokes one saved rule by deleting it. It runs off the
// UI thread.
func (m *Mobile) deleteSavedRule(server *clientcore.ServerCore, workspace, rule string) {
	serverID := server.ID()
	go func() {
		err := server.Connection().DeleteSavedRule(context.Background(), rule, workspace)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if err != nil {
				m.rulesErr = err.Error()
				return
			}
			m.rulesErr = ""
			delete(m.rulesTried, serverID)
		})
	}()
}

// updateSavedRule patches one saved rule's resource: the row re-renders as
// its listing's fresh entry, and a failure leaves the edit open with the
// page's error. It runs on the UI thread.
func (m *Mobile) updateSavedRule(server *clientcore.ServerCore, workspace string, rule clientcore.ID) {
	m.mu.Lock()
	if m.ruleEditBusy {
		m.mu.Unlock()
		return
	}
	m.ruleEditBusy = true
	resource := strings.TrimSpace(m.ruleEditDraft)
	m.mu.Unlock()
	go func() {
		_, err := server.Connection().UpdateSavedRule(context.Background(), string(rule), workspace, resource)
		m.onMain(func() {
			m.mu.Lock()
			m.ruleEditBusy = false
			if err != nil {
				m.rulesErr = err.Error()
				m.mu.Unlock()
				return
			}
			m.ruleEditID = ""
			delete(m.rulesTried, server.ID())
			m.mu.Unlock()
		})
	}()
}
