package mobileui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/ui/icons"
)

// The session list page: one workspace's sessions, newest first, children
// nested under their parents, with the filter, the inline rename, the
// two-tap delete, and the new-session action that opens a session without a
// modal.

// sessionsView builds the session list page for the stack's current
// workspace.
func (m *Mobile) sessionsView(c *ui.Context) {
	t := c.Theme()
	top := m.topRoute()
	server, _, ok := m.activeServer()
	ui.Column(c.Key("sessions-page")).Fill().Background(t.Background).Children(func() {
		ui.Row(c.Key("sessions-header")).Height(pageHeaderHeight).Padding(0, 12).Gap(8).
			AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).
			Children(func() {
				if ui.Button(c, "").Label("Back").Children(func() {
					ui.Icon(c, icons.Close)
				}).Clicked() {
					m.popRoute()
				}
				ui.Text(c, m.workspaceName(server, top.workspace)).Bold()
				ui.Spacer(c)
				if ui.Button(c, "New session").Label("New session").Clicked() {
					m.createSession(string(top.workspace))
				}
			})
		ui.Row(c).Padding(8, 12).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("session-filter"), &m.filter).Grow(1).
				Placeholder("Filter sessions").Label("Filter sessions")
		})
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(8, 12).Gap(4).FillWidth().Children(func() {
				if !ok {
					ui.Text(c, "No server attached").TextColor(t.TextMuted)
					return
				}
				members := workspaceSessionRows(server, string(top.workspace))
				var visible []groupSession
				for _, session := range members {
					if filterVisible(m.filter, session.Title) {
						visible = append(visible, session)
					}
				}
				if len(visible) == 0 {
					ui.Text(c, "No sessions").TextColor(t.TextMuted)
					return
				}
				m.sessionTree(c, server, visible, rootSessions(visible), 0)
			})
		})
	})
}

// workspaceName is a workspace's display name, the ID when the list has not
// synced yet.
func (m *Mobile) workspaceName(server *clientcore.ServerCore, workspace clientcore.ID) string {
	if server != nil {
		for _, item := range server.Workspaces() {
			if item.ID == workspace {
				return item.Name
			}
		}
	}
	return "Workspace"
}

// groupSession is one session list row's summary, in the shell's own shape.
type groupSession struct {
	ID        string
	Title     string
	Status    string
	Updated   int64
	parent    string
	depth     int
	workspace string
}

// workspaceSessionRows collects one workspace's sessions in the order the
// server's list delivered them.
func workspaceSessionRows(server *clientcore.ServerCore, workspace string) []groupSession {
	var out []groupSession
	for _, summary := range server.Summaries() {
		if string(summary.WorkspaceID) != workspace {
			continue
		}
		depth := 0
		if v, ok := summary.Depth.Get(); ok {
			depth = int(v)
		}
		row := groupSession{
			ID:        string(summary.ID),
			Title:     summary.Title,
			Status:    string(summary.Status),
			Updated:   summary.Updated,
			workspace: string(summary.WorkspaceID),
			depth:     depth,
		}
		if v, ok := summary.ParentID.Get(); ok {
			row.parent = string(v)
		}
		out = append(out, row)
	}
	return out
}

// rootSessions sorts a workspace's parent sessions, newest first. The
// children hang off them in the tree; they are not members.
func rootSessions(members []groupSession) []groupSession {
	var roots []groupSession
	for _, session := range members {
		if session.parent == "" {
			roots = append(roots, session)
		}
	}
	for i := 1; i < len(roots); i++ {
		for j := i; j > 0 && newerSession(roots[j], roots[j-1]); j-- {
			roots[j], roots[j-1] = roots[j-1], roots[j]
		}
	}
	return roots
}

// newerSession reports whether a sorts before b: the newer update wins.
func newerSession(a, b groupSession) bool {
	if a.Updated != b.Updated {
		return a.Updated > b.Updated
	}
	return a.ID > b.ID
}

// childrenOf collects the sessions nested directly under a parent.
func childrenOf(members []groupSession, parent string) []groupSession {
	var out []groupSession
	for _, session := range members {
		if session.parent == parent {
			out = append(out, session)
		}
	}
	return out
}

// sessionTree builds the list's session rows: the roots first, each root's
// children nested after it, each child's own children after it. A session
// renders exactly once: the tree walks the parent links.
func (m *Mobile) sessionTree(c *ui.Context, server *clientcore.ServerCore, members, sessions []groupSession, depth int) {
	for _, session := range sessions {
		m.sessionRow(c, server, session, depth)
		m.sessionTree(c, server, members, childrenOf(members, session.ID), depth+1)
	}
}

// sessionRow builds one session row: the title, the time, the status, the
// pending badge, and the row's own menu (rename, delete).
func (m *Mobile) sessionRow(c *ui.Context, server *clientcore.ServerCore, session groupSession, depth int) {
	t := c.Theme()
	counts := pendingBySession(server, m.core)
	pending := sessionPending(counts, clientcore.ParseID(session.ID))
	label := session.Title
	if label == "" {
		label = "Untitled session"
	}
	if m.renameID == session.ID {
		// The inline rename: a text field with apply and cancel, no modal.
		ui.Row(c.Key("rename-" + session.ID)).Gap(6).AlignItems(ui.Center).FillWidth().Children(func() {
			ui.TextInput(c.Key("rename-input"), &m.renameDraft).Grow(1).
				Placeholder("Session title").Label("Rename session")
			if ui.Button(c, "Save").Label("Apply the rename").Clicked() {
				m.applyRename(session.ID)
			}
			if ui.Button(c, "Cancel").Label("Cancel the rename").Clicked() {
				m.cancelRename()
			}
		})
		return
	}
	ui.Column(c.Key("ses-" + session.ID)).Gap(2).FillWidth().Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			open := ui.Button(c, "").Label("Session " + label).Grow(1)
			open.Children(func() {
				indent := ""
				for n := 0; n < depth; n++ {
					indent += "    "
				}
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, indent+label).Grow(1)
					if session.Status == "busy" {
						ui.Box(c).Width(8).Height(8).Radius(4).Background(t.Warning)
					}
				})
			})
			if pending > 0 {
				ui.Row(c).Padding(2, 8).Background(t.Warning).Radius(10).
					Role(ui.RoleStatus).Label(itoa(pending) + " pending").Children(func() {
					ui.Text(c, itoa(pending)).FontSize(12)
				})
			}
			if ui.Button(c, "").Label("Session actions for " + label).Children(func() {
				ui.Text(c, "⋯")
			}).Clicked() {
				m.toggleMenu(session.ID)
			}
			if open.Clicked() {
				m.selectSession(session.workspace, session.ID)
			}
		})
		ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(0, 8).Children(func() {
			ui.Text(c, relativeTime(session.Updated)).TextColor(t.TextMuted).FontSize(11)
			ui.Box(c).Width(6).Height(6).Radius(3).Background(sessionDotColor(t, session.Status))
			ui.Text(c, session.Status).TextColor(t.TextMuted).FontSize(11)
		})
		// The row menu: rename and delete. The delete asks with a second tap
		// on the same row — no modal.
		if m.menuFor == session.ID {
			ui.Column(c.Key("ses-menu-"+session.ID)).Gap(4).Padding(4, 8).
				Background(t.Surface).Radius(8).FillWidth().Children(func() {
				if ui.Button(c, "Rename").Label("Rename session").Justify(ui.Start).Clicked() {
					m.beginRename(session.ID, label)
				}
				confirm := "Delete"
				if m.menuConfirm == session.ID {
					confirm = "Tap again to delete"
				}
				if ui.Button(c, confirm).Label("Delete session").Justify(ui.Start).Clicked() {
					if m.menuConfirm == session.ID {
						m.deleteSession(session.ID)
						return
					}
					m.menuConfirm = session.ID
				}
			})
		}
	})
}

// sessionDotColor maps a session's status to a badge dot.
func sessionDotColor(t *ui.Theme, status string) ui.Color {
	switch status {
	case "busy":
		return t.Warning
	case "idle":
		return t.Success
	}
	return t.TextMuted
}

// clearMenu closes any open menu, wherever it lives.
func (m *Mobile) clearMenu() {
	m.menuFor = ""
	m.menuConfirm = ""
}

// toggleMenu opens or closes one row's menu.
func (m *Mobile) toggleMenu(id string) {
	if m.menuFor == id {
		m.menuFor = ""
	} else {
		m.menuFor = id
	}
	m.menuConfirm = ""
}

// beginRename opens the inline rename with the session's title as the
// draft.
func (m *Mobile) beginRename(id, title string) {
	m.menuFor = ""
	m.menuConfirm = ""
	m.renameID = id
	m.renameDraft = title
}

// cancelRename closes the inline rename without applying it.
func (m *Mobile) cancelRename() {
	m.renameID = ""
	m.renameDraft = ""
}

// applyRename sends the draft as the session's new title. A refused rename
// keeps the row on the server's own title: the summary's rename event
// corrects it.
func (m *Mobile) applyRename(id string) {
	title := strings.TrimSpace(m.renameDraft)
	m.renameID = ""
	m.renameDraft = ""
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		if _, err := server.Connection().UpdateSession(context.Background(),
			clientcore.ParseID(id), clientcore.UpdateSessionTitle(title)); err != nil {
			logf("rename the session: %v", err)
		}
	}()
}

// deleteSession deletes one session and closes the page it was on.
func (m *Mobile) deleteSession(id string) {
	m.menuFor = ""
	m.menuConfirm = ""
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		if err := server.Connection().DeleteSession(context.Background(), clientcore.ParseID(id)); err != nil {
			logf("delete the session: %v", err)
			return
		}
		m.onMain(func() {
			if m.activeSessionIs(id) {
				m.popRoute()
			}
		})
	}()
}
