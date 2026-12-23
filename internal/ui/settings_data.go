package ui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// ruleRow is one saved rule for the Permissions page.
type ruleRow struct {
	id       clientcore.ID
	action   string
	resource string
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

// permissionsSettings is the Permissions page's list: the workspace's saved
// rules with their deletion — deleting a saved rule is how it is revoked.
func (d *Desktop) permissionsSettings(c *ui.Context) {
	t := c.Theme()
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
	rulesCard := clientui.SettingsListCard(c, func() {
		clientui.SettingsListRow(c, clientui.SettingsListRowOptions{}, func() {
			ui.Text(c, msg(c, "settings.permissions.count", map[string]any{"count": len(rules)})).
				TextColor(t.TextMuted).FontSize(12)
		})
		for _, rule := range rules {
			rule := rule
			clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: true}, func() {
				if rule.id == d.ruleEditID {
					// The inline edit: the resource is the only editable
					// field — the action and the allow effect are not —
					// and the save patches it, the page's other edits'
					// commit gesture.
					ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						caption := ui.Text(c, rule.action).FontSize(clientui.SettingsIntroSize)
						ui.TextInput(c.Key("rule-edit"), &d.ruleEditDraft).
							Label(msg(c, "settings.permissions.resource", nil)).
							FillWidth().LabelledBy(caption)
						if ui.Button(c, msg(c, "common.save", nil)).
							Disabled(strings.TrimSpace(d.ruleEditDraft) == "").Clicked() {
							d.updateSavedRule(server, workspace, rule.id)
						}
						if ui.Button(c, msg(c, "common.cancel", nil)).Clicked() {
							d.ruleEditID = ""
						}
					})
					return
				}
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, rule.action).FontSize(clientui.SettingsIntroSize)
					ui.Text(c, rule.resource).Grow(1).FontSize(12).TextColor(t.TextMuted).SingleLine()
					if ui.Button(c.Key("rule-edit-"+string(rule.id)), msg(c, "settings.permissions.edit", nil)).Clicked() {
						d.mu.Lock()
						d.ruleEditID = rule.id
						d.ruleEditDraft = rule.resource
						d.mu.Unlock()
					}
					if ui.Button(c, msg(c, "settings.permissions.delete", nil)).Clicked() {
						d.deleteSavedRule(server, workspace, string(rule.id))
					}
				})
			})
		}
		if len(rules) == 0 && err == "" {
			clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: true}, func() {
				ui.Text(c, msg(c, "settings.permissions.none", nil)).TextColor(t.TextMuted).FontSize(12)
			})
		}
	})
	d.jumpScroll(rulesCard, "permissions.rules")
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
// UI thread.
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
			// The refetch's rows need a frame to land in: the same gesture
			// the rename's commit uses. It dispatches asynchronously — a
			// nested onMain deadlocks the headless tester, whose onMain
			// runs inline under the view lock.
			go d.onMain(func() {})
		})
	}()
}

// updateSavedRule patches one saved rule's resource: the row re-renders as
// its listing's fresh entry, and a failure leaves the edit open with the
// page's error. It runs on the UI thread.
func (d *Desktop) updateSavedRule(server *clientcore.ServerCore, workspace string, rule clientcore.ID) {
	d.mu.Lock()
	if d.ruleEditBusy {
		d.mu.Unlock()
		return
	}
	d.ruleEditBusy = true
	resource := strings.TrimSpace(d.ruleEditDraft)
	d.mu.Unlock()
	go func() {
		_, err := server.Connection().UpdateSavedRule(context.Background(), string(rule), workspace, resource)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.ruleEditBusy = false
			if err != nil {
				d.rulesErr = err.Error()
				return
			}
			d.ruleEditID = ""
			delete(d.rulesTried, server.ID())
			go d.onMain(func() {})
		})
	}()
}
