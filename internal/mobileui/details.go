package mobileui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/ui/icons"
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
			Center().Background(ui.RGBA(0, 0, 0, 0.4)).Modal()
		back.Children(func() {
			ui.Column(c.Key("details-card")).FillWidth().MaxHeight(520).
				Padding(14, 16).Gap(10).Background(t.Background).Radius(10).
				Role(ui.RoleAlertDialog).Label("Session details").Children(func() {
				ui.Row(c).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "Details").Bold()
					ui.Spacer(c)
					if ui.Button(c, "").Label("Close the details").Children(func() {
						ui.Icon(c, icons.Close)
					}).Clicked() {
						m.mu.Lock()
						m.detailsOpen = false
						m.mu.Unlock()
					}
				})
				m.detailsContent(c)
			})
		})
	})
}

// detailsContent is the details' body: the session's identity and state, the
// todo list, and the staged revert with its commit and cancel.
func (m *Mobile) detailsContent(c *ui.Context) {
	t := c.Theme()
	_, proj, ok := m.activeSession()
	if !ok {
		ui.Text(c, "No session open").TextColor(t.TextMuted)
		return
	}
	ui.Scroll(c).Grow(1).Children(func() {
		ui.Column(c).Gap(10).Children(func() {
			ui.Column(c).Gap(4).Children(func() {
				detailLine(c, "Title", sessionTitle(&proj))
				detailLine(c, "Status", string(proj.Session.Status))
				if agent := proj.Session.AgentID.Or(""); agent != "" {
					detailLine(c, "Agent", agent)
				}
				if model := proj.Session.Model.Or(""); model != "" {
					detailLine(c, "Model", model)
				}
				detailLine(c, "Workspace", string(proj.Session.WorkspaceID))
				detailLine(c, "Directory", proj.Session.Directory)
				detailLine(c, "Session ID", string(proj.Session.ID))
				detailLine(c, "Updated", relativeTime(proj.Session.Updated))
			})
			if len(proj.Todos) > 0 {
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, "Todos").Bold()
					for _, todo := range proj.Todos {
						todo := todo
						ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Box(c).Width(8).Height(8).Radius(4).
								Background(todoStatusColor(t, string(todo.Status)))
							ui.Text(c, todo.Content).Grow(1)
							ui.Text(c, string(todo.Status)).TextColor(t.TextMuted).FontSize(11)
						})
					}
				})
			}
			if revert := proj.Revert; revert != nil {
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, "A revert is staged: "+itoa(len(revert.Files))+" files").Bold()
					ui.Row(c).Gap(8).Children(func() {
						if ui.Button(c, "Commit revert").Label("Commit the staged revert").Clicked() {
							m.commitRevert(string(proj.Session.ID), string(revert.SnapshotID))
						}
						if ui.Button(c, "Cancel revert").Label("Cancel the staged revert").Clicked() {
							m.clearRevert(string(proj.Session.ID))
						}
					})
				})
			}
		})
	})
}

// detailLine is one label-and-value line.
func detailLine(c *ui.Context, label, value string) {
	t := c.Theme()
	ui.Row(c).Gap(8).Children(func() {
		ui.Text(c, label).TextColor(t.TextMuted).FontSize(12)
		ui.Text(c, value).FontSize(12)
	})
}

// todoStatusColor maps a todo's status to its dot.
func todoStatusColor(t *ui.Theme, status string) ui.Color {
	switch status {
	case "in-progress":
		return t.Accent
	case "completed":
		return t.Success
	case "cancelled":
		return t.TextMuted
	}
	return t.Warning
}
