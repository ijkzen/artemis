package mobileui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The session details: one content, two places. On a phone it opens as a
// sheet from the session header; on a tablet the collapsible right panel
// shows it directly.

// detailsSheet is the phone's details sheet.
func (m *Mobile) detailsSheet(c *ui.Context) {
	m.mu.Lock()
	open := m.detailsOpen
	m.mu.Unlock()
	if !open {
		return
	}
	t := c.Theme()
	ui.Overlay(c, func() {
		back := ui.Box(c.Key("details-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(ui.RGBA(0, 0, 0, 0.4)).Modal().Transition(clientui.BackdropTransition())
		card := ui.Column(c.Key("details-card")).FillWidth().MaxHeight(520).
			Padding(16).Gap(12).Background(t.Background).Radius(10).
			Role(ui.RoleAlertDialog).Label(msg(c, "mobile.session.details", nil)).
			Transition(clientui.DialogTransition())
		card.Children(func() {
			ui.Row(c).AlignItems(ui.Center).Children(func() {
				ui.Text(c, msg(c, "mobile.details.title", nil)).Bold()
				ui.Spacer(c)
				if ui.Button(c, "").Label(msg(c, "mobile.details.close", nil)).Children(func() {
					ui.Icon(c, icons.Close)
				}).Clicked() {
					m.mu.Lock()
					m.detailsOpen = false
					m.mu.Unlock()
				}
			})
			m.detailsContent(c)
		})
		card.AttachTo(back, ui.AnchorCenter, ui.AnchorCenter)
	})
}

// detailsContent is the details' body: the session's identity and state, the
// todo list, and the staged revert with its commit and cancel.
func (m *Mobile) detailsContent(c *ui.Context) {
	t := c.Theme()
	_, proj, ok := m.activeSession()
	if !ok {
		ui.Text(c, msg(c, "mobile.session.none", nil)).TextColor(t.TextMuted)
		return
	}
	ui.Column(c).Grow(1).Children(func() {
		ui.Scroll(c).Grow(1).Children(func() {
			ui.Column(c).Gap(12).Children(func() {
				ui.Column(c).Gap(4).Children(func() {
					detailLine(c, msg(c, "mobile.detail.title", nil), m.sessionTitle(c, &proj))
					detailLine(c, msg(c, "mobile.detail.status", nil), clientui.SessionStatusText(c, string(proj.Session.Status)))
					if agent := proj.Session.AgentID.Or(""); agent != "" {
						detailLine(c, msg(c, "mobile.detail.agent", nil), agent)
					}
					if model := proj.Session.Model.Or(""); model != "" {
						detailLine(c, msg(c, "mobile.detail.model", nil), model)
					}
					detailLine(c, msg(c, "mobile.detail.workspace", nil), string(proj.Session.WorkspaceID))
					detailLine(c, msg(c, "mobile.detail.directory", nil), proj.Session.Directory)
					detailLine(c, msg(c, "mobile.detail.sessionID", nil), string(proj.Session.ID))
					detailLine(c, msg(c, "mobile.detail.updated", nil), relativeTime(c, proj.Session.Updated))
				})
				if len(proj.Todos) > 0 {
					ui.Column(c).Gap(4).Children(func() {
						ui.Text(c, msg(c, "shell.tab.todos", nil)).Bold()
						for _, todo := range proj.Todos {
							todo := todo
							ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
								ui.Box(c).Width(8).Height(8).Radius(4).
									Background(todoStatusColor(t, string(todo.Status)))
								ui.Text(c, todo.Content).Grow(1)
								ui.Text(c, todoStatusText(c, string(todo.Status))).TextColor(t.TextMuted).FontSize(11)
							})
						}
					})
				}
				if revert := proj.Revert; revert != nil {
					ui.Column(c).Gap(4).Children(func() {
						ui.Text(c, msg(c, "panel.revertStaged",
							map[string]any{"count": len(revert.Files)})).Bold()
						ui.Row(c).Gap(8).Children(func() {
							if ui.Button(c, msg(c, "panel.commitRevert", nil)).
								Label(msg(c, "panel.commitRevert", nil)).Clicked() {
								m.commitRevert(string(proj.Session.ID), string(revert.SnapshotID))
							}
							if ui.Button(c, msg(c, "panel.cancelRevert", nil)).
								Label(msg(c, "panel.cancelRevert", nil)).Clicked() {
								m.clearRevert(string(proj.Session.ID))
							}
						})
					})
				}
			})
		})
	})
}

// detailLine is one label-and-value line.
func detailLine(c *ui.Context, label, value string) {
	t := c.Theme()
	ui.Row(c).Gap(clientui.Space8).Children(func() {
		ui.Text(c, label).TextColor(t.TextMuted).FontSize(12).SingleLine().Shrink(0)
		clientui.Tooltip(c, ui.Text(c, value).FontSize(12).Grow(1).SingleLine().TruncateMiddle(), value)
	})
}

// todoStatusColor maps a todo's status to its dot.
func todoStatusColor(t *ui.Theme, status string) ui.Color {
	switch status {
	case "in_progress":
		return t.Accent
	case "completed":
		return t.Success
	case "cancelled":
		return t.TextMuted
	}
	return t.Warning
}
