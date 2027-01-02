package mobileui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The one-window layout's documented widths: the tablet's server rail of 60
// DIP, a sidebar of 280, and a right context panel of 340. The tablet shell
// switches on width at 900 DIP.
const (
	tabletMinWidth   = 900
	railWidth        = 60
	sidebarWidth     = 280
	rightPanelWidth  = 340
	tabBarHeight     = 56
	pageHeaderHeight = 48
)

// view is the whole app: on a phone, the Sessions router, Scheduled tasks,
// or Settings under bottom tabs; on a tablet at 900 DIP or wider, the server
// rail, the sessions sidebar, the content, and a collapsible right panel.
// The app's own theme carries its accent on the current appearance.
func (m *Mobile) view(c *ui.Context) {
	m.viewMu.Lock()
	defer m.viewMu.Unlock()
	m.mu.Lock()
	toast := m.pendingToast
	m.pendingToast = nil
	m.mu.Unlock()
	if toast != nil {
		c.AddToast(*toast)
	}
	prefs := c.Preferences()
	// The neutral brand owns primary actions, links, and focus rings; the
	// desktop's accent color must not recolor them.
	prefs.Accent = ui.Color{}
	// The appearance preference overrides the system's, the way the
	// desktop's does: System follows it, Light and Dark pin the palette.
	dark := c.Theme().Dark
	m.mu.Lock()
	appearance := m.prefs.Appearance
	m.mu.Unlock()
	switch appearance {
	case appearanceLight:
		dark = false
	case appearanceDark:
		dark = true
	}
	c.SetTheme(clientui.ThemeFor(dark).WithPreferences(prefs))
	m.flushPendingRouterNav()
	m.flushSSHPendingNav()
	m.syncRouterState()
	m.syncSessionView()
	m.syncModels()
	m.ensureConfigValues()
	m.ensureProviderTitles()
	m.syncMobilePanelWorkspace()
	m.syncFiles()
	m.flushPendingNotificationRoute()
	width, _ := c.Size()
	m.viewWidth = width
	m.prunePanelSubagent()
	if int(width) >= tabletMinWidth {
		m.tabletView(c)
	} else {
		m.phoneView(c)
		m.panelSheet(c)
	}
	// Session overlays mount once at the shell root on both phone and tablet:
	// row action sheets, the rename sheet, and the named delete confirmation
	// then work identically from the list, the tablet sidebar, or a session
	// page, and never stack two sheets on one shared open flag.
	m.rowActionSheet(c)
	m.pasteSheet(c)
	m.renameSessionSheet(c)
	m.removeSessionSheet(c)
	m.heldQueueDialogView(c)
	m.serverScannerView(c)
	m.switcherSheet(c)
	m.workspaceActionSheet(c)
	m.workspaceManagementSheet(c)
	m.settingsOverlays(c)
}

// phoneView is the phone shell: the page under the platform's bottom
// destination bar. The content clears the status bar's safe area; the bar
// itself belongs to the root destinations alone — every pushed page (a
// workspace's sessions, a session, a draft) hides it (IA-01) — and hides
// under the keyboard while it shows.
func (m *Mobile) phoneView(c *ui.Context) {
	t := c.Theme()
	// MyGo's root padInsets already applies SafeArea top on iOS/Android;
	// adding c.SafeArea().top here again double-counts the status bar height.
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		ui.Column(c).Grow(1).FillWidth().Children(func() {
			m.tabPage(c)
		})
		if m.tabBarVisible() {
			m.phoneTabBar(c)
		}
	})
	m.jobOutputDialogView(c)
	m.attachmentViewerView(c)
	m.mcpResourcesDialogView(c)
	if m.activeTab() == 1 {
		clientui.AutomationsDialogs(c, m.automationController())
	}
}

// tabBarVisible reports whether the phone's bottom destination bar shows:
// the bar belongs to the root destinations — the sessions tab's workspace
// list, the automations tab, and the settings tab — and a pushed page
// hides it.
func (m *Mobile) tabBarVisible() bool {
	if m.activeTab() != 0 {
		return true
	}
	return m.topRoute().kind == routeWorkspaces
}

// tabletView is the tablet shell: the server rail, the sessions sidebar, the
// content, and a collapsible right panel.
func (m *Mobile) tabletView(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Fill().Background(t.Background).Children(func() {
		m.rail(c)
		m.sidebar(c)
		m.mu.Lock()
		panelOpen := m.panelOpen
		m.mu.Unlock()
		if panelOpen {
			ui.Split(c, &m.panelWidth, func() {
				ui.Column(c).FillWidth().FillHeight().Children(func() {
					m.tabPage(c)
				})
			}, func() {
				m.panelView(c, m.panelWidth)
			}).
				SplitSecond().
				SplitLimits(ui.SplitLimits{
					FirstMin:  clientui.PaneContentMinWidth,
					SecondMin: clientui.PaneMinWidth,
				}).
				SplitReset(m.defaultPanelWidth()).
				Grow(1).FillHeight()
			m.persistMobilePanelWidth(c)
		} else {
			ui.Column(c).Grow(1).FillHeight().Children(func() {
				m.tabPage(c)
			})
		}
	})
	m.jobOutputDialogView(c)
	m.attachmentViewerView(c)
	m.mcpResourcesDialogView(c)
	if m.activeTab() == 1 {
		clientui.AutomationsDialogs(c, m.automationController())
	}
}

func (m *Mobile) activeTab() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tab
}

// tabCrossfade is MyGo's ui.Router fadeTime (150ms EaseOut) applied between
// bottom-tab roots, using ElementTransition so the outgoing tab leaves as a
// snapshot copy (never re-running its router.View).
func tabCrossfade() ui.ElementTransition {
	return ui.ElementTransition{
		Animation: &ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut},
		Enter:     &ui.Motion{},
		Exit:      &ui.Motion{},
	}
}

// tabPage renders the active bottom tab's router (or Scheduled tasks page)
// inside a cross-fading stage: bottom-tab switches fade 150ms while each
// router's own ui.Router.View slides its push and pop transitions.
func (m *Mobile) tabPage(c *ui.Context) {
	m.ensureRouter()
	tab := m.activeTab()
	t := c.Theme()
	key := "tab-sessions"
	switch tab {
	case 1:
		key = "tab-automations"
	case 2:
		key = "tab-settings"
	}
	fade := tabCrossfade()
	ui.Box(c.Key("mobile-tab-stage")).Grow(1).FillWidth().Background(t.Background).Children(func() {
		ui.Column(c.Key(key)).Absolute().Fill().Background(t.Background).Transition(fade).Children(func() {
			switch tab {
			case 1:
				m.automationsTabView(c)
			case 2:
				m.settingsRouter.View(c, func(r *ui.Route) { m.settingsRouteView(c, r) })
			default:
				m.sessionsRouter.View(c, func(r *ui.Route) { m.sessionsRouteView(c, r) })
			}
		})
	})
}

// sessionsRouteView builds one Sessions route from r's own parameters. While
// a push/pop slide runs, ui.Router also calls it for the leaving entry, whose
// session page renders a read-only snapshot instead of a second live binding.
func (m *Mobile) sessionsRouteView(c *ui.Context, r *ui.Route) {
	switch {
	case r.Match("/sessions"):
		m.workspacesView(c)
	case r.Match("/sessions/w/{ws}/draft"):
		if r.Path() == m.sessionsRouterPath() {
			m.sessionPageView(c)
		} else {
			m.draftSnapshotView(c)
		}
	case r.Match("/sessions/w/{ws}/s/{ses}"):
		if r.Path() == m.sessionsRouterPath() {
			m.sessionPageView(c)
		} else {
			m.sessionSnapshotView(c, r.Param("ses"))
		}
	case r.Match("/sessions/w/{ws}"):
		ws := r.Param("ws")
		if m.viewWidth >= tabletMinWidth {
			// On a tablet the left sidebar already lists sessions.
			ui.Column(c.Key("tablet-session-prompt")).Grow(1).FillWidth().Center().Padding(24).Children(func() {
				ui.Text(c, msg(c, "mobile.session.none", nil)).FontSize(16).TextColor(c.Theme().TextMuted)
			})
			return
		}
		m.sessionsView(c, ws)
	default:
		m.workspacesView(c)
	}
}

// settingsRouteView builds one Settings route from r's own pattern and
// params, never reading another page's inner-form flags to pick its body.
func (m *Mobile) settingsRouteView(c *ui.Context, r *ui.Route) {
	switch {
	case r.Match(settingsRootPath):
		m.settingsCategoryList(c)
	case r.Match(mcpFormRoutePath):
		m.mcpFormView(c)
	case r.Match(agentFormRoutePath):
		m.agentFormView(c)
	case r.Match(skillFormRoutePath):
		m.skillFormView(c)
	case r.Match(commandFormRoutePath):
		m.commandFormView(c)
	case r.Match(workspaceFormRoutePath):
		m.workspaceAddView(c)
	case r.Match(providerNewRoutePath):
		if server, _, ok := m.activeServer(); ok {
			m.providerDetailPage(c, server, true)
		} else {
			m.settingsCategoryList(c)
		}
	case r.Match(providerDetailPrefix + "{id}"):
		if server, _, ok := m.activeServer(); ok {
			m.providerDetailRoutePage(c, server, r.Param("id"), r.Path() == m.settingsRouterPath())
		} else {
			m.settingsCategoryList(c)
		}
	case r.Match("/settings/{cat}"):
		m.settingsCategoryListPage(c, r.Param("cat"))
	default:
		m.settingsCategoryList(c)
	}
}

// rail is the tablet's server rail: one entry per attached server with a
// state dot, and the settings gear at the bottom. Each entry is a 44×44
// touch action (A11Y-03); the active server reads through its pressed
// surface, one selected-state signal beside the dot (COL-07).
func (m *Mobile) rail(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("rail")).Width(railWidth).FillHeight().Gap(12).Padding(8, 8).
		AlignItems(ui.Center).
		Label(msg(c, "mobile.rail", nil)).
		BorderWidth(0, 1, 0, 0).BorderColor(t.Border).
		Children(func() {
			for _, serverID := range m.core.Servers() {
				serverID := serverID
				state, ok := m.serverState(serverID)
				if !ok {
					continue
				}
				label := "Server " + m.serverDisplayName(serverID)
				active := m.activeServerIs(serverID)
				ui.Column(c.Key("rail-" + serverID)).Gap(2).AlignItems(ui.Center).Children(func() {
					icon := clientui.QuietIcon(c, "rail-server-"+serverID, label, label, icons.Server,
						clientui.QuietIconOptions{Density: clientui.DensityComfortable})
					if active {
						icon.Background(t.SurfacePressed)
					}
					if icon.Clicked() {
						m.selectServer(serverID)
					}
					ui.Box(c).Width(8).Height(8).Radius(4).
						Background(stateDotColor(t, state))
				})
			}
			ui.Spacer(c)
			if clientui.QuietIcon(c, "rail-settings", msg(c, "shell.rail.settings", nil),
				msg(c, "shell.rail.settings", nil), icons.Settings,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.setTab(2)
			}
		})
}

// sidebar is the tablet's sessions sidebar: the workspace groups with their
// sessions, filtered by the search field, with status badges and nested
// children.
func (m *Mobile) sidebar(c *ui.Context) {
	ui.Themed(c, clientui.SidebarTheme(c.Theme())).FillHeight().Children(func() {
		t := c.Theme()
		server, _, ok := m.activeServer()
		ui.Column(c.Key("sidebar")).Width(sidebarWidth).FillHeight().Padding(12, 12).Gap(8).
			Label(msg(c, "mobile.sidebar", nil)).Background(t.Background).
			BorderWidth(0, 1, 0, 0).BorderColor(t.Border).
			Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "Artemis").Bold()
					ui.Spacer(c)
				})
				scheduledLabel := msg(c, "shell.automations", nil)
				scheduled := clientui.QuietRow(c, "tablet-automations-entry", m.activeTab() == 1, func() {
					ui.Icon(c, icons.CalendarClock).FontSize(20).TextColor(t.Text)
					ui.Text(c, scheduledLabel).FontSize(16 * clientui.TextScale(c)).Grow(1).SingleLine()
				}, clientui.QuietRowOptions{Density: clientui.DensityComfortable}).Label(scheduledLabel)
				if scheduled.Clicked() {
					m.setTab(1)
				}
				ui.TextInput(c.Key("tablet-filter"), &m.filter).Placeholder(msg(c, "shell.searchSessions", nil)).
					Label(msg(c, "shell.filterSessions", nil))
				ui.Scroll(c).Grow(1).Children(func() {
					ui.Column(c).Gap(12).Children(func() {
						if !ok {
							ui.Text(c, msg(c, "shell.noServer", nil)).TextColor(t.TextMuted)
							return
						}
						m.workspaceGroups(c, server)
					})
				})
			})
	})
}

// workspaceGroups lays the active server's workspace groups and their
// session trees out, filtered by the shell's filter.
func (m *Mobile) workspaceGroups(c *ui.Context, server *clientcore.ServerCore) {
	counts := clientui.PendingBySession(server, m.core)
	members := make([]groupSession, 0, len(server.Summaries()))
	for _, summary := range server.Summaries() {
		parent := ""
		if v, ok := summary.ParentID.Get(); ok {
			parent = string(v)
		}
		if parent != "" {
			// Subagent child sessions stay out of the sidebar session rows.
			continue
		}
		depth := 0
		if v, ok := summary.Depth.Get(); ok {
			depth = int(v)
		}
		row := groupSession{
			ID:      string(summary.ID),
			Title:   m.sessionRowTitle(server, string(summary.ID), summary.Title),
			Status:  string(summary.Status),
			Updated: summary.Updated,
			Unread:  clientui.SessionUnread(summary),
		}
		row.parent = parent
		row.depth = depth
		row.workspace = string(summary.WorkspaceID)
		members = append(members, row)
	}
	for _, workspace := range server.Workspaces() {
		workspace := workspace
		var group []groupSession
		for _, session := range members {
			if session.workspace == string(workspace.ID) {
				group = append(group, session)
			}
		}
		var visible []groupSession
		for _, session := range group {
			if filterVisible(m.filter, session.Title) {
				visible = append(visible, session)
			}
		}
		if len(visible) == 0 {
			continue
		}
		ui.Column(c.Key("ws-" + string(workspace.ID))).Gap(4).Children(func() {
			id := string(workspace.ID)
			pending := 0
			for _, session := range group {
				pending += clientui.PendingOf(counts, session.ID)
			}
			collapsed := m.wsCollapsed[id] && strings.TrimSpace(m.filter) == ""
			clientui.ProjectRow(c, clientui.ProjectRowOptions{
				Key: id, Name: workspace.Name, Root: workspace.Root, Pending: pending,
				Density: clientui.DensityComfortable,
				OnToggle: func() {
					if m.wsCollapsed == nil {
						m.wsCollapsed = map[string]bool{}
					}
					m.wsCollapsed[id] = !m.wsCollapsed[id]
				},
			})
			if !collapsed {
				m.sessionTreeFlat(c, server, visible, rootSessions(visible), 0)
			}
		})
	}
	m.tasksGroup(c, server, members)
}

// tasksGroup is the tablet sidebar's loose-task section: sessions started
// without a project workspace, with its own new-task action. The section is
// hidden only while a filter matches none of its rows.
func (m *Mobile) tasksGroup(c *ui.Context, server *clientcore.ServerCore, members []groupSession) {
	t := c.Theme()
	id := string(clientcore.LooseWorkspaceID)
	var tasks, visible []groupSession
	for _, session := range members {
		if session.workspace != id {
			continue
		}
		tasks = append(tasks, session)
		if filterVisible(m.filter, session.Title) {
			visible = append(visible, session)
		}
	}
	filtering := strings.TrimSpace(m.filter) != ""
	if filtering && len(visible) == 0 {
		return
	}
	ui.Column(c.Key("tasks-group")).Gap(4).Children(func() {
		collapsed := m.wsCollapsed[id] && !filtering
		ui.Row(c.Key("tasks-header")).Gap(8).AlignItems(ui.Center).Children(func() {
			toggle := ui.ButtonBase(c.Key("tasks-toggle")).Justify(ui.Start).AlignItems(ui.Center).
				Gap(6).Grow(1).Height(44).Padding(0, 12)
			toggle.Label(msg(c, "sidebar.tasks", nil))
			toggle.Children(func() {
				ui.Text(c, msg(c, "sidebar.tasks", nil)).TextColor(t.TextMuted).FontSize(13)
			})
			if toggle.Clicked() {
				if m.wsCollapsed == nil {
					m.wsCollapsed = map[string]bool{}
				}
				m.wsCollapsed[id] = !m.wsCollapsed[id]
			}
			newLabel := msg(c, "sidebar.newTask", nil)
			if clientui.QuietIcon(c, "tasks-new", newLabel, newLabel, icons.MessageCirclePlus,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.openDraft(id)
			}
		})
		if collapsed {
			return
		}
		if len(tasks) == 0 {
			ui.Text(c, msg(c, "sidebar.noTasks", nil)).TextColor(t.TextMuted).FontSize(13).
				Padding(4, 16)
			return
		}
		m.sessionTreeFlat(c, server, visible, rootSessions(visible), 0)
	})
}

// sessionTreeFlat builds the sidebar's session rows: the roots first, each
// root's children nested after it, each child's own children after it.
func (m *Mobile) sessionTreeFlat(c *ui.Context, server *clientcore.ServerCore, members, sessions []groupSession, depth int) {
	for _, session := range sessions {
		m.sidebarRow(c, server, session, depth)
		m.sessionTreeFlat(c, server, members, childrenOf(members, session.ID), depth+1)
	}
}

// sidebarRow is one sidebar session row: the title, a tap to open, its status
// and pending metadata, and the row action sheet by long-press, hover/focus
// action button, or keyboard (LIST-04).
func (m *Mobile) sidebarRow(c *ui.Context, server *clientcore.ServerCore, session groupSession, depth int) {
	counts := clientui.PendingBySession(server, m.core)
	label := session.Title
	if label == "" {
		label = msg(c, "shell.untitled", nil)
	}
	row := clientui.SessionRow(c, clientui.SessionRowOptions{
		Key: session.ID, Title: label, Status: session.Status,
		RelativeTime: relativeTime(c, session.Updated), Depth: depth,
		Selected: session.ID == m.activeSessionID, Pending: clientui.PendingOf(counts, session.ID),
		Unread: session.Unread, Density: clientui.DensityComfortable, Worktree: session.worktree,
		OnOpen: func() { m.selectSession(session.workspace, session.ID) },
		OnLongPress: func() {
			m.openRowMenu(session.ID)
		},
		Actions: m.sessionRowActions(c, session.ID, label),
	})
	if row.Shortcut(ui.Shift, ui.KeyF10) || row.Shortcut(0, ui.KeyContextMenu) {
		m.openRowMenu(session.ID)
	}
}

// syncSessionView mirrors the open session's projection into the
// transcript. The core's revision advances with every projection mutation —
// a fresh sync read, a durable event, a streaming delta, an optimistic
// prompt echo — so the rows rebuild whenever any of those landed.
func (m *Mobile) syncSessionView() {
	m.mu.Lock()
	sessionID := m.activeSessionID
	m.mu.Unlock()
	if sessionID == "" {
		if m.shownSession != "" {
			m.transcript = newMobileTranscript()
			m.open = nil
			m.scroll = nil
			m.running = nil
			m.copied = nil
			m.shownSession = ""
			m.shownRevision = 0
		}
		return
	}
	revision := m.core.Revision()
	if sessionID == m.shownSession && revision == m.shownRevision {
		return
	}
	fresh := sessionID != m.shownSession
	if fresh {
		// A session change carries nothing over, including which rows the
		// user had opened and which pages the user had loaded earlier.
		m.open = nil
		m.scroll = nil
		m.running = nil
		m.copied = nil
		m.transcript = newMobileTranscript()
		m.transcript.earlier = m.loadEarlierPage
	}
	_, proj, ok := m.activeSession()
	if !ok {
		// A session change carries nothing over before the new session's
		// projection has synced.
		m.transcript = newMobileTranscript()
		m.transcript.earlier = m.loadEarlierPage
		m.shownSession = sessionID
		m.shownRevision = revision
		return
	}
	entries := transcriptEntries(&proj)
	m.syncHistoryFolding(entries)
	m.transcript.setEntries(entries, fresh)
	m.shownSession = sessionID
	m.shownRevision = revision
}

// activeSessionIs reports whether the named session is the open one.
func (m *Mobile) activeSessionIs(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeSessionID == id
}

// stateDotColorShared aliases the shared state dot color for tests.
var _ = clientkit.StateLive
