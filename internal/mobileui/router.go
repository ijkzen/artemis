package mobileui

import (
	"log"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// uiView renders a view function as window content.
func uiView(fn func(c *ui.Context)) *ui.Content { return ui.View(fn) }

// routeKind names one page of the Sessions router.
type routeKind uint8

const (
	routeWorkspaces  routeKind = iota // the workspace list with the server switcher
	routeSessions                     // one workspace's session list
	routeSessionPage                  // one session's page
)

// route is one page of the Sessions router stack.
type route struct {
	kind      routeKind
	workspace clientcore.ID
	session   clientcore.ID
	// draft marks a session page that has no server session yet: the
	// workspace's new-session draft, created by its first prompt.
	draft bool
}

// pushRoute opens a page on top of the Sessions stack.
func (m *Mobile) pushRoute(r route) {
	m.mu.Lock()
	m.stack = append(m.stack, r)
	if r.kind == routeSessionPage {
		if r.draft {
			m.activeSessionID = ""
		} else {
			m.activeSessionID = string(r.session)
		}
	}
	m.mu.Unlock()
	m.clearMenu()
	m.mu.Lock()
	m.panelOpen = false
	m.mu.Unlock()
	m.saveNavigation()
}

// popRoute closes the top page. The workspace list stays at the bottom. A
// draft page leaves its composer state behind for the next New session.
func (m *Mobile) popRoute() {
	m.flushComposerDraft()
	m.mu.Lock()
	if len(m.stack) <= 1 {
		m.mu.Unlock()
		return
	}
	closing := m.stack[len(m.stack)-1]
	m.stack = m.stack[:len(m.stack)-1]
	top := m.stack[len(m.stack)-1]
	if top.kind == routeSessionPage {
		if top.draft {
			m.activeSessionID = ""
		} else {
			m.activeSessionID = string(top.session)
		}
	} else {
		m.activeSessionID = ""
	}
	m.mu.Unlock()
	if closing.kind == routeSessionPage && closing.draft {
		m.stashDraft(string(closing.workspace))
	}
	m.clearMenu()
	m.mu.Lock()
	m.panelOpen = false
	m.mu.Unlock()
	m.syncComposerScope()
	m.saveNavigation()
}

// popToWorkspaces closes every page above the workspace list.
func (m *Mobile) popToWorkspaces() {
	top := m.topRoute()
	if top.kind == routeSessionPage && top.draft {
		m.stashDraft(string(top.workspace))
	}
	m.mu.Lock()
	m.flushComposerDraft()
	if len(m.stack) > 0 {
		m.stack = m.stack[:1]
	}
	m.activeSessionID = ""
	m.mu.Unlock()
	m.syncComposerScope()
	m.saveNavigation()
}

// topRoute copies the stack's top page.
func (m *Mobile) topRoute() route {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.stack) == 0 {
		return route{kind: routeWorkspaces}
	}
	return m.stack[len(m.stack)-1]
}

// selectServer makes one server the shell's active server and reopens its
// workspace list. Drafts are server-scoped: a switch drops them.
func (m *Mobile) selectServer(serverID string) {
	m.flushComposerDraft()
	m.mu.Lock()
	m.activeServerID = serverID
	m.activeSessionID = ""
	m.stack = []route{{kind: routeWorkspaces}}
	m.mu.Unlock()
	m.drafts = nil
	m.titleHints = nil
	m.composerScope = ""
	m.composer.Reset()
	m.clearMenu()
	m.clearSheet()
	m.mu.Lock()
	m.panelOpen = false
	m.mu.Unlock()
	m.saveNavigation()
}

// selectSession opens one session's page: the connection syncs it and the
// page shows its projection. A draft page below is stashed and replaced so
// the stack keeps its shape.
func (m *Mobile) selectSession(workspace, sessionID string) {
	if top, active := m.draftActive(); active {
		m.stashDraft(string(top.workspace))
		m.popRoute()
	}
	m.mu.Lock()
	m.tab = 0
	m.mu.Unlock()
	m.pushRoute(route{kind: routeSessionPage, workspace: clientcore.ParseID(workspace),
		session: clientcore.ParseID(sessionID)})
	_, _, ok := m.activeServer()
	if ok {
		m.updateSessionFocus()
		m.refreshCommands(clientcore.ParseID(workspace))
		m.refreshSkills(clientcore.ParseID(workspace))
	}
	m.syncComposerScope()
	if _, serverID, ok := m.activeServer(); ok {
		m.core.MarkAttentionSeen(serverID, clientcore.ParseID(sessionID))
		if server, err := m.core.Server(serverID); err == nil {
			// The unread marker clears the same way: seeing the session is
			// reading it.
			server.MarkSessionRead(clientcore.ParseID(sessionID))
		}
	}
	m.jobDialog.open = false
	m.jobDialog = mobileJobOutput{}
	m.clearSheet()
}

// activeServer returns the active attached server.
func (m *Mobile) activeServer() (*clientcore.ServerCore, string, bool) {
	m.mu.Lock()
	serverID := m.activeServerID
	m.mu.Unlock()
	if serverID == "" {
		return nil, "", false
	}
	server, err := m.core.Server(serverID)
	if err != nil {
		return nil, "", false
	}
	return server, serverID, true
}

// activeSession returns the attached server and the open session's
// projection.
func (m *Mobile) activeSession() (*clientcore.ServerCore, clientcore.SessionProjection, bool) {
	server, _, ok := m.activeServer()
	if !ok {
		return nil, clientcore.SessionProjection{}, false
	}
	m.mu.Lock()
	sessionID := m.activeSessionID
	m.mu.Unlock()
	if sessionID == "" {
		return nil, clientcore.SessionProjection{}, false
	}
	proj, ok := server.Session(clientcore.ParseID(sessionID))
	return server, proj, ok
}

// setTab switches the bottom tab.
func (m *Mobile) setTab(tab int) {
	m.mu.Lock()
	m.tab = tab
	m.mu.Unlock()
	m.saveNavigation()
}

// saveNavigation records where the user is: server, workspace, session, tab,
// and settings page. Navigation only — never conversation.
func (m *Mobile) saveNavigation() {
	m.mu.Lock()
	state := m.saveState.State()
	switch m.tab {
	case 2:
		state.Tab = "settings"
	case 1:
		state.Tab = "automations"
	default:
		state.Tab = "sessions"
	}
	// The Settings stack's top page rides along, so the app reopens on the
	// pushed category when it came back there.
	state.SettingsPage = m.saveSettingsPageLocked()
	state.Server = m.activeServerID
	state.Workspace = ""
	state.Session = ""
	if len(m.stack) > 0 {
		top := m.stack[len(m.stack)-1]
		if top.kind == routeSessions || top.kind == routeSessionPage {
			state.Workspace = top.workspace
		}
		if top.kind == routeSessionPage {
			state.Session = top.session
		}
	}
	if m.activeSessionID != "" {
		state.Session = clientcore.ParseID(m.activeSessionID)
	}
	m.mu.Unlock()
	if err := m.saveState.Set(state); err != nil {
		logf("save the navigation: %v", err)
	}
}

// restoreNavigation reopens where the user was: the saved server, session,
// and tab — navigation only, never conversation. The shell's lock is taken
// one span at a time: it never covers an activeServer call, which locks
// again itself.
func (m *Mobile) restoreNavigation() {
	state := m.saveState.State()
	m.mu.Lock()
	switch state.Tab {
	case "settings":
		m.tab = 2
	case "automations":
		m.tab = 1
	}
	// The saved settings category reopens under the lock the navigation
	// already holds; the helper locks, so the known check is inlined.
	if knownSettingsCategory(state.SettingsPage) {
		m.settingsStack = []string{state.SettingsPage}
	}
	if state.Server != "" {
		if _, err := m.core.Server(state.Server); err == nil {
			m.activeServerID = state.Server
		}
	}
	m.mu.Unlock()

	server, _, ok := m.activeServer()
	m.mu.Lock()
	stack := []route{{kind: routeWorkspaces}}
	if ok && state.Workspace != "" {
		stack = append(stack, route{kind: routeSessions, workspace: state.Workspace})
		if state.Session != "" {
			stack = append(stack, route{kind: routeSessionPage,
				workspace: state.Workspace, session: state.Session})
		}
	}
	m.stack = stack
	if ok && state.Session != "" {
		m.activeSessionID = string(state.Session)
	}
	m.mu.Unlock()
	if ok && state.Session != "" {
		_ = server.SetFocus(clientcore.IDs(state.Session))
		m.refreshCommands(state.Workspace)
		m.refreshSkills(state.Workspace)
	}
}

// logf is the shell's log prefix.
func logf(format string, args ...any) {
	log.Printf("mobileui: "+format, args...)
}
