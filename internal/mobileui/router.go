package mobileui

import (
	"log"
	"net/url"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// uiView renders a view function as window content.
func uiView(fn func(c *ui.Context)) *ui.Content { return ui.View(fn) }

// Mobile navigation uses MyGo's official ui.Router. Sessions and Settings
// each own a ui.Router so switching bottom tabs keeps each tab's own stack,
// while tabPage renders only the visible tab's router. Because only one
// ui.Router is built per frame, MyGo's own KeyBack shortcut, predictive back
// gesture (edgeBack), and backAvailable reporting belong to the visible
// stack. Deeper paths extend their parent's segments so TransitionAuto
// slides pushes in from the right and pops back out.

const (
	sessionsRootPath = "/sessions"
	tasksRootPath    = "/tasks"
	settingsRootPath = "/settings"

	mcpFormRoutePath       = "/settings/mcp/form"
	agentFormRoutePath     = "/settings/agents/form"
	skillFormRoutePath     = "/settings/skills/form"
	commandFormRoutePath   = "/settings/commands/form"
	workspaceFormRoutePath = "/settings/workspaces/new"
	providerNewRoutePath   = "/settings/providers/new"
	providerDetailPrefix   = "/settings/providers/p/"
)

// routeKind names one page of the Sessions router stack.
type routeKind uint8

const (
	routeWorkspaces  routeKind = iota // the workspace list with the server switcher
	routeSessions                     // one workspace's session list
	routeSessionPage                  // one session's page
)

// route is one Sessions location, derived from the sessions router's path.
type route struct {
	kind      routeKind
	workspace clientcore.ID
	session   clientcore.ID
	// draft marks a session page that has no server session yet: the
	// workspace's new-session draft, created by its first prompt.
	draft bool
}

func sessionListPath(workspace string) string {
	return sessionsRootPath + "/w/" + url.PathEscape(workspace)
}

func sessionDetailPath(workspace, session string) string {
	return sessionListPath(workspace) + "/s/" + url.PathEscape(session)
}

func draftRoutePath(workspace string) string {
	return sessionListPath(workspace) + "/draft"
}

func settingsCategoryPath(category string) string {
	return settingsRootPath + "/" + category
}

func providerDetailRoutePath(id string) string {
	return providerDetailPrefix + url.PathEscape(id)
}

func unescapeRouteSeg(s string) string {
	if v, err := url.PathUnescape(s); err == nil {
		return v
	}
	return s
}

func pathForRoute(r route) string {
	switch r.kind {
	case routeSessions:
		return sessionListPath(string(r.workspace))
	case routeSessionPage:
		if r.draft {
			return draftRoutePath(string(r.workspace))
		}
		return sessionDetailPath(string(r.workspace), string(r.session))
	default:
		return sessionsRootPath
	}
}

// routeFromMobilePath derives the Sessions route from a sessions router path.
func routeFromMobilePath(p string) route {
	root := route{kind: routeWorkspaces}
	rest, ok := strings.CutPrefix(p, sessionsRootPath+"/w/")
	if !ok || rest == "" {
		return root
	}
	parts := strings.Split(rest, "/")
	if parts[0] == "" {
		return root
	}
	ws := clientcore.ParseID(unescapeRouteSeg(parts[0]))
	switch {
	case len(parts) == 1:
		return route{kind: routeSessions, workspace: ws}
	case len(parts) == 2 && parts[1] == "draft":
		return route{kind: routeSessionPage, workspace: ws, draft: true}
	case len(parts) == 3 && parts[1] == "s" && parts[2] != "":
		return route{kind: routeSessionPage, workspace: ws, session: clientcore.ParseID(unescapeRouteSeg(parts[2]))}
	default:
		return root
	}
}

// ensureRouter lazily builds both routers so zero-value Mobile structs in
// unit tests work without NewMobile. UI-thread only (or pre-concurrency).
func (m *Mobile) ensureRouter() {
	if m.sessionsRouter == nil {
		m.sessionsRouter = ui.NewRouter(sessionsRootPath)
	}
	if m.settingsRouter == nil {
		m.settingsRouter = ui.NewRouter(settingsRootPath)
	}
}

// sessionsRouterPath and settingsRouterPath return the cached paths mirrored
// by the last UI-thread sync under m.mu, so background callbacks never touch
// ui.Router (which calls into ui's single-threaded engine on Push/Back).
func (m *Mobile) sessionsRouterPath() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.curSessionsPath == "" {
		return sessionsRootPath
	}
	return m.curSessionsPath
}

func (m *Mobile) settingsRouterPath() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.curSettingsPath == "" {
		return settingsRootPath
	}
	return m.curSettingsPath
}

type pendingRouterNav struct {
	settings bool   // true -> settings router, false -> sessions router
	kind     string // "push", "replace", "back", "reset", "open-draft", "switch-draft"
	path     string // route path, or workspace/project id for draft intents
	extra    string // switch-draft: originating draft workspace id
}

// queueSessionsNav and queueSettingsNav record a navigation intent from a
// background/m.onMain callback without touching ui.Router. m.view's
// flushPendingRouterNav executes them on the UI thread before building.
func (m *Mobile) queueSessionsNav(kind, path string, extra ...string) {
	op := pendingRouterNav{settings: false, kind: kind, path: path}
	if len(extra) > 0 {
		op.extra = extra[0]
	}
	m.mu.Lock()
	m.pendingNavOps = append(m.pendingNavOps, op)
	m.mu.Unlock()
}

func (m *Mobile) queueSettingsNav(kind, path string) {
	m.mu.Lock()
	m.pendingNavOps = append(m.pendingNavOps, pendingRouterNav{settings: true, kind: kind, path: path})
	m.mu.Unlock()
}

// flushPendingRouterNav runs queued navigation intents on the UI thread.
func (m *Mobile) flushPendingRouterNav() {
	m.mu.Lock()
	if len(m.pendingNavOps) == 0 {
		m.mu.Unlock()
		return
	}
	ops := m.pendingNavOps
	m.pendingNavOps = nil
	m.mu.Unlock()

	for _, op := range ops {
		if op.settings {
			switch op.kind {
			case "push":
				m.pushSettingsPath(op.path)
			case "replace":
				m.replaceSettingsPath(op.path)
			case "back":
				m.backSettingsTo(op.path)
			}
			continue
		}
		switch op.kind {
		case "push":
			m.pushSessionsPath(op.path)
		case "replace":
			m.replaceSessionsPath(op.path)
		case "back":
			m.backSessionsTo(op.path)
		case "reset":
			m.popToWorkspaces()
		case "finish-remove-server":
			m.finishRemoveServer(op.path)
		case "open-draft":
			m.openDraft(op.path)
		case "switch-draft":
			if top, active := m.draftActive(); active && string(top.workspace) == op.extra {
				m.selectDraftProjectNow(op.path)
			}
		}
	}
}

func (m *Mobile) sessionsRouterPathUnlocked() string {
	if m.sessionsRouter == nil {
		return sessionsRootPath
	}
	return m.sessionsRouter.Path()
}

func (m *Mobile) settingsRouterPathUnlocked() string {
	if m.settingsRouter == nil {
		return settingsRootPath
	}
	return m.settingsRouter.Path()
}

func (m *Mobile) pushSessionsPath(target string) {
	m.ensureRouter()
	m.sessionsRouter.Push(target)
	m.syncSessionsRouter()
}

func (m *Mobile) replaceSessionsPath(target string) {
	m.ensureRouter()
	m.sessionsRouter.Replace(target)
	m.syncSessionsRouter()
}

func (m *Mobile) backSessionsTo(fallback string) {
	m.ensureRouter()
	if m.sessionsRouter.CanGoBack() {
		m.sessionsRouter.Back()
	} else {
		m.sessionsRouter.Replace(fallback)
	}
	m.syncSessionsRouter()
}

// pushRoute opens a page on top of the Sessions stack.
func (m *Mobile) pushRoute(r route) {
	m.pushSessionsPath(pathForRoute(r))
}

// popRoute closes the top Sessions page. The workspace list stays at the bottom.
func (m *Mobile) popRoute() {
	p := m.sessionsRouterPath()
	if p == sessionsRootPath || !strings.HasPrefix(p, sessionsRootPath+"/") {
		return
	}
	m.backSessionsTo(sessionsRootPath)
}

// popToWorkspaces closes every page above the workspace list without changing
// the active bottom tab.
func (m *Mobile) popToWorkspaces() {
	m.ensureRouter()
	for m.sessionsRouter.CanGoBack() {
		m.sessionsRouter.Back()
	}
	m.sessionsRouter.Replace(sessionsRootPath)
	m.syncSessionsRouter()
	m.mu.Lock()
	m.activeSessionID = ""
	m.mu.Unlock()
	m.syncComposerScope()
	m.saveNavigation()
}

// topRoute copies the route the Sessions router shows (path-derived).
func (m *Mobile) topRoute() route {
	return routeFromMobilePath(m.sessionsRouterPath())
}

// selectServer makes one server the shell's active server and reopens its
// workspace list. Drafts are server-scoped: a switch drops them.
func (m *Mobile) selectServer(serverID string) {
	m.flushComposerDraft()
	m.mu.Lock()
	m.activeServerID = serverID
	m.mu.Unlock()
	m.ensureRouter()
	for m.sessionsRouter.CanGoBack() {
		m.sessionsRouter.Back()
	}
	m.sessionsRouter.Replace(sessionsRootPath)
	m.syncSessionsRouter()
	m.mu.Lock()
	m.drafts = nil
	m.titleHints = nil
	m.composerScope = ""
	m.mu.Unlock()
	m.composer.Reset()
	m.clearMenu()
	m.clearSheet()
	m.mu.Lock()
	m.panelOpen = false
	m.mu.Unlock()
	m.saveNavigation()
}

// selectSession opens one session's page on the Sessions tab: the connection
// syncs it and the page shows its projection. A draft page below is stashed
// and replaced so the stack keeps its shape.
func (m *Mobile) selectSession(workspace, sessionID string) {
	m.ensureRouter()
	alreadyOpen := m.sessionsRouterPath() == sessionDetailPath(workspace, sessionID)
	if _, active := m.draftActive(); active {
		m.popRoute()
	}
	m.mu.Lock()
	m.tab = 0
	m.mu.Unlock()
	m.pushSessionsPath(sessionDetailPath(workspace, sessionID))
	if alreadyOpen {
		m.markSessionOpened(workspace, sessionID)
	}
}

// markSessionOpened applies the attention/read/focus side effects of opening
// a session (also run by syncSessionsRouter on router-driven navigation).
func (m *Mobile) markSessionOpened(workspace, sessionID string) {
	m.updateSessionFocus()
	m.refreshCommands(clientcore.ParseID(workspace))
	m.refreshSkills(clientcore.ParseID(workspace))
	m.jobDialog.open = false
	m.jobDialog = mobileJobOutput{}
	m.clearSheet()
	if _, serverID, ok := m.activeServer(); ok {
		m.core.MarkAttentionSeen(serverID, clientcore.ParseID(sessionID))
		if server, err := m.core.Server(serverID); err == nil {
			// Seeing the session is reading it.
			server.MarkSessionRead(clientcore.ParseID(sessionID))
		}
	}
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

// setTab switches the bottom tab, keeping each tab's own router stack intact.
func (m *Mobile) setTab(tab int) {
	m.mu.Lock()
	m.tab = tab
	m.mu.Unlock()
	m.saveNavigation()
}

// syncRouterState syncs both routers into shell state (no-ops on unchanged
// locations). Called at the top of each view build to catch ui.Router's own
// KeyBack handling and predictive-back gesture commits, and after programmatic
// navigation for immediate state. Never call with m.mu held.
func (m *Mobile) syncRouterState() {
	m.syncSessionsRouter()
	m.syncSettingsRouter()
}

func (m *Mobile) syncSessionsRouter() {
	m.ensureRouter()
	loc := m.sessionsRouter.Location()
	path := m.sessionsRouter.Path()

	m.mu.Lock()
	m.curSessionsPath = path
	if loc == m.lastSessionsLoc {
		m.mu.Unlock()
		return
	}
	prevPath := m.lastSessionsPath
	m.lastSessionsLoc, m.lastSessionsPath = loc, path

	prevRoute := routeFromMobilePath(prevPath)
	nextRoute := routeFromMobilePath(path)
	oldSession := m.activeSessionID
	nextSession := ""
	if nextRoute.kind == routeSessionPage && !nextRoute.draft {
		nextSession = string(nextRoute.session)
	}
	m.activeSessionID = nextSession
	m.mu.Unlock()

	if prevPath != "" {
		m.flushComposerDraft()
		if prevRoute.kind == routeSessionPage && prevRoute.draft {
			m.stashDraft(string(prevRoute.workspace))
		}
	}
	m.clearMenu()
	m.mu.Lock()
	m.panelOpen = false
	m.mu.Unlock()
	m.syncComposerScope()

	if prevPath != "" && nextRoute.kind == routeSessionPage && !nextRoute.draft && nextSession != oldSession {
		m.markSessionOpened(string(nextRoute.workspace), nextSession)
	} else {
		m.clearSheet()
		m.jobDialog.open = false
		m.jobDialog = mobileJobOutput{}
	}
	m.saveNavigation()
}

// saveNavigation records where the user is: server, workspace, session, tab,
// and settings page. Navigation only — never conversation.
func (m *Mobile) saveNavigation() {
	m.mu.Lock()
	if m.restoringNav {
		m.mu.Unlock()
		return
	}
	state := m.saveState.State()
	switch m.tab {
	case 2:
		state.Tab = "settings"
	case 1:
		state.Tab = "automations"
	default:
		state.Tab = "sessions"
	}
	state.SettingsPage = settingsCategoryFromPath(m.curSettingsPath)
	state.Server = m.activeServerID
	state.Workspace = ""
	state.Session = ""
	top := routeFromMobilePath(m.curSessionsPath)
	if top.kind == routeSessions || top.kind == routeSessionPage {
		state.Workspace = top.workspace
	}
	if top.kind == routeSessionPage {
		state.Session = top.session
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
// and tab — navigation only, never conversation. It rebuilds each router's
// own stack from its root so back after a cold start walks down the same stack.
func (m *Mobile) restoreNavigation() {
	m.ensureRouter()
	state := m.saveState.State()
	m.mu.Lock()
	m.restoringNav = true
	switch state.Tab {
	case "settings":
		m.tab = 2
	case "automations":
		m.tab = 1
	default:
		m.tab = 0
	}
	m.lastSessionsLoc, m.lastSettingsLoc = "", ""
	m.mu.Unlock()

	if state.Server != "" {
		if _, err := m.core.Server(state.Server); err == nil {
			m.mu.Lock()
			m.activeServerID = state.Server
			m.mu.Unlock()
		}
	}

	for m.sessionsRouter.CanGoBack() {
		m.sessionsRouter.Back()
	}
	m.sessionsRouter.Replace(sessionsRootPath)
	if _, _, ok := m.activeServer(); ok && state.Workspace != "" {
		m.sessionsRouter.Push(sessionListPath(string(state.Workspace)))
		if state.Session != "" {
			m.sessionsRouter.Push(sessionDetailPath(string(state.Workspace), string(state.Session)))
		}
	}

	for m.settingsRouter.CanGoBack() {
		m.settingsRouter.Back()
	}
	m.settingsRouter.Replace(settingsRootPath)
	if knownSettingsCategory(state.SettingsPage) {
		m.settingsRouter.Push(settingsCategoryPath(state.SettingsPage))
	}

	m.syncRouterState()
	m.mu.Lock()
	m.curSessionsPath = m.sessionsRouterPathUnlocked()
	m.curSettingsPath = m.settingsRouterPathUnlocked()
	m.restoringNav = false
	activeSession := m.activeSessionID
	m.mu.Unlock()

	// Restoring is initial: syncSessionsRouter's prevPath=="" branch skips
	// markSessionOpened, so explicitly focus and load the restored session.
	if server, _, ok := m.activeServer(); ok && activeSession != "" {
		_ = server.SetFocus(clientcore.IDs(clientcore.ParseID(activeSession)))
		ws := m.topRoute().workspace
		m.refreshCommands(ws)
		m.refreshSkills(ws)
	}
}

// logf is the shell's log prefix.
func logf(format string, args ...any) {
	log.Printf("mobileui: "+format, args...)
}
