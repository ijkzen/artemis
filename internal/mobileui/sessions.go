package mobileui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The session list page: one workspace's sessions, newest first, children
// nested under their parents. The platform top bar carries the back action,
// the workspace's name, and the new-session action; the filter and the
// automations entry stay pinned under it, and the rows delete through an
// action sheet with a named confirmation (LIST-05, CPY-05).

// sessionsView builds the session list page for the stack's current
// workspace.
func (m *Mobile) sessionsView(c *ui.Context) {
	t := c.Theme()
	top := m.topRoute()
	server, _, ok := m.activeServer()
	backLabel := msg(c, "common.back", nil)
	newLabel := msg(c, "mobile.sessions.new", nil)
	ui.Column(c.Key("sessions-page")).Fill().Background(t.Background).Children(func() {
		m.pageTitleBar(c, m.workspaceName(c, server, top.workspace),
			func() {
				if clientui.QuietIcon(c, "sessions-back", backLabel, backLabel, icons.ArrowLeft,
					clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
					m.popRoute()
				}
			},
			func() {
				add := clientui.QuietIcon(c, "sessions-new", newLabel, newLabel, icons.Plus,
					clientui.QuietIconOptions{Density: clientui.DensityComfortable})
				// A send in flight holds the composer; a second draft would
				// race it, so the action stands visible but off (IA-08).
				add.Disabled(m.composer.sending)
				if add.Clicked() {
					m.openDraft(string(top.workspace))
				}
			})
		// The Scheduled tasks entry went to its own bottom tab.
		ui.Column(c).Padding(8, 16, 8, 16).Gap(4).FillWidth().Children(func() {
			ui.TextInput(c.Key("session-filter"), &m.filter).Grow(1).
				Placeholder(msg(c, "shell.searchSessions", nil)).Label(msg(c, "shell.filterSessions", nil))
		})
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(4).FillWidth().Children(func() {
				if !ok {
					ui.Text(c, msg(c, "shell.noServer", nil)).TextColor(t.TextMuted)
					return
				}
				members := m.workspaceSessionRows(server, string(top.workspace))
				var visible []groupSession
				for _, session := range members {
					if filterVisible(m.filter, session.Title) {
						visible = append(visible, session)
					}
				}
				if len(visible) == 0 {
					m.sessionsEmpty(c)
					return
				}
				m.sessionTree(c, server, visible, rootSessions(visible), 0)
			})
		})
		m.rowActionSheet(c)
	})
}

// sessionsEmpty is the no-sessions state: one sentence of explanation and
// the page's primary action (IA-03, STA-空).
func (m *Mobile) sessionsEmpty(c *ui.Context) {
	t := c.Theme()
	top := m.topRoute()
	ui.Column(c.Key("sessions-empty")).FillWidth().Padding(24, 0).Gap(12).
		AlignItems(ui.Center).Children(func() {
		ui.Text(c, msg(c, "mobile.sessions.none", nil)).TextColor(t.TextMuted).
			Justify(ui.Center)
		add := ui.Button(c, msg(c, "mobile.sessions.new", nil)).Label(msg(c, "mobile.sessions.new", nil)).
			Height(44).Padding(0, 16).Radius(8).
			Background(t.Accent).TextColor(t.AccentText)
		if add.Clicked() {
			m.openDraft(string(top.workspace))
		}
	})
}

// workspaceName is a workspace's display name, the ID when the list has not
// synced yet. The loose-task workspace is shown with its localized section
// name, since it is not one of the user's projects.
func (m *Mobile) workspaceName(c *ui.Context, server *clientcore.ServerCore, workspace clientcore.ID) string {
	if clientcore.IsLooseWorkspace(workspace) {
		return msg(c, "sidebar.tasks", nil)
	}
	if server != nil {
		for _, item := range server.Workspaces() {
			if item.ID == workspace {
				return item.Name
			}
		}
	}
	return msg(c, "mobile.sessions.workspace", nil)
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
// server's list delivered them, with the first message's excerpt standing in
// until the generated title arrives.
func (m *Mobile) workspaceSessionRows(server *clientcore.ServerCore, workspace string) []groupSession {
	var out []groupSession
	for _, summary := range server.Summaries() {
		if string(summary.WorkspaceID) != workspace {
			continue
		}
		if parent, ok := summary.ParentID.Get(); ok && parent != "" {
			// Subagent child sessions are not rows in the session list; they
			// open from the activity capsule, as on the desktop shell.
			continue
		}
		depth := 0
		if v, ok := summary.Depth.Get(); ok {
			depth = int(v)
		}
		row := groupSession{
			ID:        string(summary.ID),
			Title:     m.sessionRowTitle(server, string(summary.ID), summary.Title),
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
// pending badge, and the row's own menu action (rename, delete).
func (m *Mobile) sessionRow(c *ui.Context, server *clientcore.ServerCore, session groupSession, depth int) {
	counts := clientui.PendingBySession(server, m.core)
	pending := clientui.PendingOf(counts, session.ID)
	label := session.Title
	if label == "" {
		label = msg(c, "shell.untitled", nil)
	}
	if m.renameID == session.ID {
		// The inline rename: a text field with apply and cancel, no modal.
		ui.Row(c.Key("rename-" + session.ID)).Gap(8).AlignItems(ui.Center).FillWidth().Children(func() {
			ui.TextInput(c.Key("rename-input"), &m.renameDraft).Grow(1).
				Placeholder(msg(c, "mobile.sessions.title", nil)).Label(msg(c, "mobile.sessions.rename", nil))
			if ui.Button(c, msg(c, "common.save", nil)).Label(msg(c, "mobile.sessions.applyRename", nil)).
				Height(44).Padding(0, 12).Clicked() {
				m.applyRename(session.ID)
			}
			if ui.Button(c, msg(c, "common.cancel", nil)).Label(msg(c, "mobile.sessions.cancelRename", nil)).
				Height(44).Padding(0, 12).Clicked() {
				m.cancelRename()
			}
		})
		return
	}
	ui.Column(c.Key("ses-" + session.ID)).Gap(2).FillWidth().Children(func() {
		clientui.SessionRow(c, clientui.SessionRowOptions{
			Key: session.ID, Title: label, Status: session.Status,
			RelativeTime: relativeTime(c, session.Updated), Depth: depth, Pending: pending,
			Density: clientui.DensityComfortable, AlwaysShowActions: true,
			OnOpen: func() { m.selectSession(session.workspace, session.ID) },
			Actions: func() {
				actionsLabel := msg(c, "mobile.sessions.actions", map[string]any{"title": label})
				if clientui.QuietIcon(c, "ses-more-"+session.ID, actionsLabel, actionsLabel, icons.Ellipsis,
					clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
					m.openRowMenu(session.ID)
				}
			},
		})
	})
}

// openRowMenu opens one session row's action sheet.
func (m *Mobile) openRowMenu(id string) {
	m.menuFor = id
	m.actionSheetOpen = true
}

// rowActionSheet is the open session row's actions: rename, and delete —
// which confirms in its own named dialog (LIST-05, CPY-05).
func (m *Mobile) rowActionSheet(c *ui.Context) {
	m.mu.Lock()
	id := m.menuFor
	open := m.actionSheetOpen
	m.mu.Unlock()
	if id == "" || !open {
		return
	}
	title := m.rowTitle(id)
	// Fall back to the raw ID when the title is not synced yet; the sheet
	// still names the row it acts on.
	clientui.MobileActionSheet(c, &m.actionSheetOpen, clientui.MobileActionSheetOptions{Title: title},
		clientui.MobileAction{
			Label: msg(c, "common.rename", nil),
			OnTap: func() { m.beginRename(id, title) },
		},
		clientui.MobileAction{
			Label:       msg(c, "common.delete", nil),
			Destructive: true,
			OnTap: func() {
				m.menuFor = ""
				m.deleteSessionID = id
			},
		},
	)
	if !m.actionSheetOpen && m.menuFor == id {
		// The sheet went away by a tap outside or a drag: the menu closes
		// with it.
		m.menuFor = ""
	}
}

// rowTitle is one listed session's display title, resolved on the active
// server: the generated title or the first message's excerpt.
func (m *Mobile) rowTitle(id string) string {
	server, _, ok := m.activeServer()
	if !ok {
		return ""
	}
	return m.sessionRowTitle(server, id, "")
}

// removeSessionSheet confirms one session's deletion, naming the session
// and what goes with it (CPY-05).
func (m *Mobile) removeSessionSheet(c *ui.Context) {
	if m.deleteSessionID == "" {
		return
	}
	m.mu.Lock()
	id := m.deleteSessionID
	m.mu.Unlock()
	title := m.rowTitle(id)
	name := title
	if name == "" {
		name = msg(c, "shell.untitled", nil)
	}
	t := c.Theme()
	ui.Overlay(c, func() {
		back := ui.Box(c.Key("session-remove-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(ui.RGBA(0, 0, 0, 0.4)).Modal().Transition(clientui.BackdropTransition())
		card := ui.Column(c.Key("session-remove-card")).MaxWidth(420).Padding(12, 16).Gap(8).
			Background(t.Background).Radius(10).Role(ui.RoleAlertDialog).
			Label(msg(c, "mobile.sessions.delete", nil)).
			Transition(clientui.DialogTransition())
		card.Children(func() {
			ui.Text(c, msg(c, "mobile.sessions.delete", nil)).Bold()
			ui.Text(c, msg(c, "mobile.sessions.deleteBody", map[string]any{"name": name})).
				TextColor(t.TextMuted).FontSize(12)
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, msg(c, "common.cancel", nil)).Clicked() {
					m.deleteSessionID = ""
				}
				if ui.Button(c, msg(c, "common.delete", nil)).TextColor(t.Danger).Clicked() {
					m.deleteSessionID = ""
					m.deleteSession(id)
				}
			})
		})
		card.AttachTo(back, ui.AnchorCenter, ui.AnchorCenter)
	})
}

// clearMenu closes any open menu, wherever it lives.
func (m *Mobile) clearMenu() {
	m.menuFor = ""
}

// beginRename opens the inline rename with the session's title as the
// draft.
func (m *Mobile) beginRename(id, title string) {
	m.menuFor = ""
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
			delete(m.titleHints, id)
			if m.activeSessionIs(id) {
				m.popRoute()
			}
		})
	}()
}
