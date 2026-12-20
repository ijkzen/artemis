package mobileui

import (
	"strings"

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

// view is the whole app: on a phone, the Sessions router or Settings under
// bottom tabs; on a tablet at 900 DIP or wider, the server rail, the
// sessions sidebar, the content, and a collapsible right panel. The app's
// own theme carries its accent on the current appearance.
func (m *Mobile) view(c *ui.Context) {
	m.viewMu.Lock()
	defer m.viewMu.Unlock()
	prefs := c.Preferences()
	// The neutral brand owns primary actions, links, and focus rings; the
	// desktop's accent color must not recolor them.
	prefs.Accent = ui.Color{}
	c.SetTheme(clientui.ThemeFor(c.Theme().Dark).WithPreferences(prefs))
	m.syncSessionView()
	m.syncModels()
	width, _ := c.Size()
	if int(width) >= tabletMinWidth {
		m.tabletView(c)
		return
	}
	m.phoneView(c)
}

// phoneView is the phone shell: the page under the bottom tabs. The content
// clears the status bar, and the tabs' padding keeps them clear of the home
// indicator's safe area.
func (m *Mobile) phoneView(c *ui.Context) {
	t := c.Theme()
	top, _, _, _ := c.SafeArea()
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		ui.Column(c).Grow(1).FillWidth().Padding(top, 0, 0, 0).Children(func() {
			m.tabPage(c)
		})
		m.tabBar(c)
	})
	m.jobOutputDialogView(c)
	m.attachmentViewerView(c)
	m.mcpResourcesDialogView(c)
	if m.topRoute().kind == routeAutomations {
		clientui.AutomationsDialogs(c, m.automationController())
	}
}

// tabletView is the tablet shell: the server rail, the sessions sidebar, the
// content, and a collapsible right panel.
func (m *Mobile) tabletView(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Fill().Background(t.Background).Children(func() {
		m.rail(c)
		m.sidebar(c)
		ui.Column(c).Grow(1).FillHeight().Children(func() {
			m.tabPage(c)
		})
		m.mu.Lock()
		detailsOpen := m.detailsOpen
		m.mu.Unlock()
		if detailsOpen {
			m.rightPanel(c)
		}
	})
	m.jobOutputDialogView(c)
	m.attachmentViewerView(c)
	m.mcpResourcesDialogView(c)
	if m.topRoute().kind == routeAutomations {
		clientui.AutomationsDialogs(c, m.automationController())
	}
}

// tabPage renders the active tab's page: the Sessions router or Settings.
func (m *Mobile) tabPage(c *ui.Context) {
	m.mu.Lock()
	tab := m.tab
	m.mu.Unlock()
	switch tab {
	case 1:
		m.settingsView(c)
	default:
		m.sessionsRouter(c)
	}
}

// sessionsRouter renders the Sessions stack's top page: the workspace list,
// the session list or the session page.
func (m *Mobile) sessionsRouter(c *ui.Context) {
	switch m.topRoute().kind {
	case routeSessions:
		m.sessionsView(c)
	case routeSessionPage:
		m.sessionPageView(c)
	case routeAutomations:
		m.automationsView(c)
	default:
		m.workspacesView(c)
	}
}

// tabBar is the phone's bottom tabs: Sessions and Settings, with the pending
// badge mirroring every server's waiting count on the Sessions tab.
func (m *Mobile) tabBar(c *ui.Context) {
	m.mu.Lock()
	tab := m.tab
	m.mu.Unlock()
	t := c.Theme()
	_, _, safeBottom, _ := c.SafeArea()
	total := 0
	for _, serverID := range m.core.Servers() {
		server, err := m.core.Server(serverID)
		if err != nil {
			continue
		}
		total += clientui.PendingTotal(clientui.PendingBySession(server, m.core))
	}
	ui.Row(c.Key("tab-bar")).Height(tabBarHeight).FillWidth().
		Padding(0, 0, safeBottom, 0).
		Label(msg(c, "mobile.tabBar", nil)).Role(ui.RoleTabList).
		Background(t.Surface).
		BorderWidth(1, 0, 0, 0).BorderColor(t.Border).
		Children(func() {
			m.tabItem(c, msg(c, "mobile.tab.sessionsLabel", nil), msg(c, "mobile.tab.sessions", nil), 0, tab, total)
			m.tabItem(c, msg(c, "mobile.tab.settingsLabel", nil), msg(c, "mobile.tab.settings", nil), 1, tab, 0)
		})
}

// tabItem is one bottom tab with its badge.
func (m *Mobile) tabItem(c *ui.Context, label, title string, index, active, badge int) {
	t := c.Theme()
	button := ui.Button(c, "").Label(label).Grow(1).FillHeight()
	button.Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Center().Children(func() {
			if index == active {
				ui.Text(c, title).Bold().TextColor(t.Text)
			} else {
				ui.Text(c, title).TextColor(t.TextMuted)
			}
			if badge > 0 {
				ui.Box(c).Width(8).Height(8).Radius(4).Background(t.Danger)
			}
		})
	})
	if button.Clicked() {
		m.setTab(index)
	}
}

// rail is the tablet's server rail: one entry per attached server with a
// state dot, and the settings gear at the bottom.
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
				ui.Column(c.Key("rail-" + serverID)).Gap(2).AlignItems(ui.Center).Children(func() {
					button := ui.Button(c, "").Label("Server " + m.serverDisplayName(serverID)).
						Children(func() { ui.Icon(c, icons.Server) })
					if m.activeServerIs(serverID) {
						button.Background(t.Accent)
					}
					if button.Clicked() {
						m.selectServer(serverID)
					}
					ui.Box(c).Width(8).Height(8).Radius(4).
						Background(stateDotColor(t, state))
				})
			}
			ui.Spacer(c)
			if ui.Button(c, "").Label(msg(c, "shell.rail.settings", nil)).Children(func() {
				ui.Icon(c, icons.Settings)
			}).Clicked() {
				m.setTab(1)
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
				scheduled := clientui.QuietRow(c, "tablet-automations-entry", m.topRoute().kind == routeAutomations, func() {
					ui.Icon(c, icons.CalendarClock).FontSize(20).TextColor(t.Text)
					ui.Text(c, scheduledLabel).FontSize(16 * clientui.TextScale(c)).Grow(1).SingleLine()
				}, clientui.QuietRowOptions{Density: clientui.DensityComfortable}).Label(scheduledLabel)
				if scheduled.Clicked() {
					m.openAutomationsRoute(route{})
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

// sidebarRow is one sidebar session row: the title, a tap to open, and its
// pending badge.
func (m *Mobile) sidebarRow(c *ui.Context, server *clientcore.ServerCore, session groupSession, depth int) {
	counts := clientui.PendingBySession(server, m.core)
	clientui.SessionRow(c, clientui.SessionRowOptions{
		Key: session.ID, Title: session.Title, Status: session.Status,
		RelativeTime: relativeTime(c, session.Updated), Depth: depth,
		Selected: session.ID == m.activeSessionID, Pending: clientui.PendingOf(counts, session.ID),
		Density: clientui.DensityComfortable,
		OnOpen:  func() { m.selectSession(session.workspace, session.ID) },
	})
}

// rightPanel is the tablet's collapsible right panel: the session details
// the phone opens as a sheet.
func (m *Mobile) rightPanel(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("right-panel")).Width(rightPanelWidth).FillHeight().Padding(8, 12).Gap(8).
		Label(msg(c, "shell.contextPanel", nil)).
		BorderWidth(0, 0, 0, 1).BorderColor(t.Border).
		Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, msg(c, "mobile.detailsTab", nil)).Bold()
				ui.Spacer(c)
				if ui.Button(c, "").Label(msg(c, "mobile.closePanel", nil)).Children(func() {
					ui.Icon(c, icons.Close)
				}).Clicked() {
					m.mu.Lock()
					m.detailsOpen = false
					m.mu.Unlock()
				}
			})
			m.detailsContent(c)
		})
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
			m.transcript = mobileTranscript{}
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
		// user had opened.
		m.open = nil
		m.scroll = nil
		m.running = nil
		m.copied = nil
	}
	_, proj, ok := m.activeSession()
	if !ok {
		// A session change carries nothing over before the new session's
		// projection has synced.
		m.transcript = mobileTranscript{}
		m.shownSession = sessionID
		m.shownRevision = revision
		return
	}
	entries := transcriptEntries(&proj)
	m.syncHistoryFolding(entries)
	m.transcript = mobileTranscript{entries: entries}
	m.shownSession = sessionID
	m.shownRevision = revision
}

// mobileTranscript is the open session's rendered entries, mirrored from
// the projection on each revision bump.
type mobileTranscript struct {
	entries []clientui.TranscriptEntry
}

// activeSessionIs reports whether the named session is the open one.
func (m *Mobile) activeSessionIs(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeSessionID == id
}

// stateDotColorShared aliases the shared state dot color for tests.
var _ = clientkit.StateLive
