package mobileui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The workspaces page: the Sessions tab's root. The platform top bar carries
// the page title and a single trailing More menu holding the server switcher,
// add-project, and QR scan actions; the list is the platform's grouped rows,
// one per project plus the loose-task entry. The server switcher is a bottom
// sheet.

// workspacesView builds the workspace list page.
func (m *Mobile) workspacesView(c *ui.Context) {
	t := c.Theme()
	server, _, ok := m.activeServer()
	ui.Column(c.Key("workspaces-page")).Fill().Background(t.Background).Children(func() {
		m.workspacesBar(c)
		if !ok {
			// With no server attached, center the single prompt horizontally
			// and vertically in the whole content area between the bars.
			ui.Box(c.Key("workspaces-no-server")).Grow(1).FillWidth().Padding(24).Center().Children(func() {
				ui.Text(c, msg(c, "shell.noServer", nil)).TextColor(t.TextMuted).TextAlign(ui.Center)
			})
		} else {
			scroll := ui.Scroll(c.Key("workspaces-scroll")).Grow(1).FillWidth()
			if m.pullToRefresh(pullTargetWorkspaces, scroll, &m.workspacesRefresh) {
				m.startPullRefresh(server, &m.workspacesRefresh)
			}
			scroll.Children(func() {
				// SPC-03: the page's own margin is 16 on mobile; SPC-04 keeps the
				// sections 12 apart under one scroll.
				ui.Column(c).Padding(4, 0, 24, 0).Gap(12).FillWidth().Children(func() {
					counts := clientui.PendingBySession(server, m.core)
					m.tasksRow(c, server, counts)
					mobile.Section(c, msg(c, "mobile.workspaces.projects", nil), func() {
						workspaces := server.Workspaces()
						for _, workspace := range workspaces {
							workspace := workspace
							m.workspaceRow(c, server, counts, workspace)
						}
						if len(workspaces) == 0 {
							m.workspacesEmpty(c)
						}
					})
				})
			})
		}
	})
}

// workspacesBar is the page's top bar: the title and a single trailing More
// action. Its menu carries Switch server and Add project while a server is
// attached, plus QR scanning in every state.
func (m *Mobile) workspacesBar(c *ui.Context) {
	switchLabel := msg(c, "mobile.workspaces.switchServer", nil)
	addLabel := msg(c, "shell.addProject", nil)
	moreLabel := msg(c, "mobile.workspaces.more", nil)
	scanLabel := msg(c, "mobile.scan.menu", nil)
	_, _, hasServer := m.activeServer()
	m.pageTitleBar(c, msg(c, "mobile.tab.sessions", nil), nil, func() {
		more := clientui.QuietIcon(c, "workspaces-more", moreLabel, moreLabel, icons.Ellipsis,
			clientui.QuietIconOptions{Density: clientui.DensityComfortable})
		more.PopoverMenuButton(func(menu *ui.Menu) {
			if hasServer {
				if menu.Item(switchLabel).ID("workspaces-switch").Chosen() {
					m.switcherOpen = true
				}
				if menu.Item(addLabel).ID("workspaces-add").Chosen() {
					m.openMobileProjectEditorCreate()
				}
			}
			if menu.Item(scanLabel).ID("workspaces-more-scan").Chosen() {
				m.openServerScanner()
			}
		}, ui.PopoverMenuButtonOptions{Panel: func(panel ui.Element) {
			clientui.MenuPanel(c.Theme(), panel)
			panel.Padding(clientui.Space4)
		}})
	})
}

// workspacesEmpty is the no-projects state: one sentence of explanation and
// the page's primary action (IA-03, STA-空).
func (m *Mobile) workspacesEmpty(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("workspaces-empty")).FillWidth().Padding(24, 0).Gap(12).
		AlignItems(ui.Center).Children(func() {
		ui.Text(c, msg(c, "mobile.workspaces.none", nil)).TextColor(t.TextMuted).
			Justify(ui.Center)
		add := ui.Button(c, msg(c, "shell.addProject", nil)).Label(msg(c, "shell.addProject", nil)).
			Height(44).Padding(0, 16).Radius(8).
			Background(t.Accent).TextColor(t.AccentText)
		if add.Clicked() {
			m.openWorkspaceEditor("register", clientcore.Workspace{})
		}
	})
}

// switcherSheet lists the attached servers in a bottom sheet: name, link
// type, state, and pending count. The active one is marked; tapping another
// switches.
func (m *Mobile) switcherSheet(c *ui.Context) {
	clientui.MobileSheet(c, &m.switcherOpen, clientui.MobileSheetOptions{
		Detents: []float32{0.55},
		Label:   msg(c, "mobile.workspaces.switcher", nil),
	}, func() {
		t := c.Theme()
		ui.Column(c).Padding(4, 0, 24, 0).Gap(4).FillWidth().Children(func() {
			ui.Text(c, msg(c, "mobile.workspaces.servers", nil)).FontSize(20).
				FontWeight(600).Padding(0, 16, 8, 16)
			for _, serverID := range m.core.Servers() {
				serverID := serverID
				m.switcherRow(c, serverID)
			}
			if len(m.core.Servers()) == 0 {
				ui.Text(c, msg(c, "settings.servers.none", nil)).TextColor(t.TextMuted)
			}
		})
	})
}

// switcherRow is one server's row in the switcher sheet.
func (m *Mobile) switcherRow(c *ui.Context, serverID string) {
	t := c.Theme()
	server, err := m.core.Server(serverID)
	if err != nil {
		return
	}
	entry, named := m.registry.Get(serverID)
	link := "direct"
	if named && entry.Link != "" {
		link = string(entry.Link)
	}
	state := server.State()
	pending := clientui.PendingTotal(clientui.PendingBySession(server, m.core))
	active := m.activeServerIs(serverID)
	name := m.serverDisplayName(serverID)
	row := mobile.ListRow(c.Key("switch-"+serverID), mobile.RowOptions{
		Title:    name,
		Subtitle: link + " · " + string(state),
		Trailing: func() {
			if active {
				ui.Icon(c, icons.Check).FontSize(20).TextColor(t.Text)
			}
			if pending > 0 {
				ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(2, 8).Background(t.SurfacePressed).Radius(10).
					Role(ui.RoleStatus).Label(clientui.PendingLabel(c, pending)).Children(func() {
					ui.Box(c).Width(6).Height(6).Radius(3).Background(t.Warning)
					ui.Text(c, itoa(pending)).FontSize(12).TextColor(t.Text)
				})
			}
			ui.Box(c).Width(8).Height(8).Radius(4).Background(stateDotColor(t, state))
		},
	})
	if row.Clicked() {
		m.switcherOpen = false
		m.selectServer(serverID)
	}
}

// workspaceRow is one project's row: its single-line name, running sessions,
// and pending approvals. Tapping it opens the session list; long-pressing it
// opens the row's bottom action sheet.
func (m *Mobile) workspaceRow(c *ui.Context, server *clientcore.ServerCore, counts map[string]int, workspace clientcore.Workspace) {
	running, pending, _ := workspaceStats(server, counts, workspace)
	access := msg(c, "mobile.workspaces.access", map[string]any{"name": workspace.Name})
	row := mobile.ListRow(c.Key("workspace-row-"+string(workspace.ID)), mobile.RowOptions{
		Title: workspace.Name,
		Trailing: func() {
			m.workspaceRowStats(c, running, pending)
		},
	})
	row = row.Focusable().Label(access)
	if row.Clicked() {
		m.pushRoute(route{kind: routeSessions, workspace: workspace.ID})
	}
	if row.LongPressed() || row.Shortcut(ui.Shift, ui.KeyF10) || row.Shortcut(0, ui.KeyContextMenu) {
		m.menuFor = "workspace:" + string(workspace.ID)
		m.actionSheetOpen = true
	}
}

// workspaceActionSheet is a project row's long-press menu: the app's own
// bottom action sheet (LIST-05), not the platform's native pop-up menu,
// whose selection never reaches ui.Menu on Android.
func (m *Mobile) workspaceActionSheet(c *ui.Context) {
	m.mu.Lock()
	target := m.menuFor
	open := m.actionSheetOpen
	m.mu.Unlock()
	id, ok := strings.CutPrefix(target, "workspace:")
	if !ok || !open {
		return
	}
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	var workspace clientcore.Workspace
	found := false
	for _, item := range server.Workspaces() {
		if string(item.ID) == id {
			workspace, found = item, true
			break
		}
	}
	if !found {
		return
	}
	newAction := clientui.MobileAction{
		Label:    msg(c, "shell.newSessionIn", map[string]any{"workspace": workspace.Name}),
		Disabled: m.composer.sending || mobilePrimaryUnavailable(workspace),
		OnTap:    func() { m.prepareMobileProjectDraft(string(workspace.ID)) },
	}
	if m.composer.sending {
		newAction.Hint = msg(c, "mobile.sessions.newSendingHint", nil)
	} else if hint := mobilePrimaryDisabledHint(workspace); hint != "" {
		newAction.Hint = hint
	}
	actions := []clientui.MobileAction{
		newAction,
		{
			Label: msg(c, "project.editor.edit", nil),
			OnTap: func() { m.openMobileProjectEditorEdit(workspace) },
		},
	}
	for _, rootPath := range mobileWorkspaceRootPaths(workspace) {
		rootPath := rootPath
		actions = append(actions, clientui.MobileAction{
			Label:    msg(c, "project.viewFilesIn", map[string]any{"path": rootPath}),
			Disabled: mobilePrimaryUnavailable(workspace),
			OnTap:    func() { m.openProjectFilesInRoot(workspace.ID, rootPath) },
		})
	}
	actions = append(actions,
		clientui.MobileAction{
			Label:    msg(c, "sidebar.copyProjectPath", nil),
			Disabled: workspace.Root == "",
			OnTap:    func() { m.copyRowText(c, workspace.Root) },
		},
		clientui.MobileAction{
			Label: msg(c, "common.manage", nil),
			OnTap: func() { m.openWorkspaceEditor("overview", workspace) },
		},
		clientui.MobileAction{
			Label:       msg(c, "common.delete", nil),
			Destructive: true,
			OnTap:       func() { m.openWorkspaceEditor("delete", workspace) },
		},
	)
	clientui.MobileActionSheet(c, &m.actionSheetOpen, clientui.MobileActionSheetOptions{Title: workspace.Name}, actions...)
	if !m.actionSheetOpen && m.menuFor == target {
		// The sheet went away by a tap outside or a drag: the menu closes
		// with it.
		m.menuFor = ""
	}
}

// workspaceRowStats is one project row's trailing counts: its running
// sessions in words and its pending asks in the status chip.
func (m *Mobile) workspaceRowStats(c *ui.Context, running, pending int64) {
	t := c.Theme()
	if running > 0 {
		ui.Text(c, msg(c, "mobile.workspaces.running",
			map[string]any{"count": int(running)})).TextColor(t.Warning).FontSize(12).SingleLine()
	}
	if pending > 0 {
		ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(2, 8).Background(t.SurfacePressed).Radius(10).
			Role(ui.RoleStatus).Label(clientui.PendingLabel(c, int(pending))).Children(func() {
			ui.Box(c).Width(6).Height(6).Radius(3).Background(t.Warning)
			ui.Text(c, itoa(int(pending))).FontSize(12).TextColor(t.Text)
		})
	}
}

// tasksRow is the loose-task entry at the top of the workspaces page: a
// single-line row above the Projects section that opens the loose-task
// session list. It has no management action, because the workspace belongs
// to the server.
func (m *Mobile) tasksRow(c *ui.Context, server *clientcore.ServerCore, counts map[string]int) {
	looseID := clientcore.LooseWorkspaceID
	running, pending, activity := workspaceStatsFor(server, counts, looseID, 0)
	mobile.Section(c, "", func() {
		row := mobile.ListRow(c.Key("tasks-row"), mobile.RowOptions{
			Title: msg(c, "sidebar.tasks", nil),
			Trailing: func() {
				m.workspaceRowStats(c, running, pending)
				if activity > 0 {
					ui.Text(c, relativeTime(c, activity)).FontSize(12).
						TextColor(c.Theme().TextMuted).SingleLine()
				}
			},
			Disclosure: true,
		})
		if row.Clicked() {
			m.pushRoute(route{kind: routeSessions, workspace: looseID})
		}
	})
}

// workspaceStats is one workspace card's numbers: its running sessions, its
// pending asks, and its newest activity (the newest session update, the
// workspace's creation when it has none).
func workspaceStats(server *clientcore.ServerCore, counts map[string]int, workspace clientcore.Workspace) (running, pending, activity int64) {
	return workspaceStatsFor(server, counts, workspace.ID, workspace.Created)
}

// workspaceStatsFor computes one workspace's card numbers by its ID.
func workspaceStatsFor(server *clientcore.ServerCore, counts map[string]int, workspaceID clientcore.ID, created int64) (running, pending, activity int64) {
	activity = created
	for _, summary := range server.Summaries() {
		if summary.WorkspaceID != workspaceID {
			continue
		}
		if summary.Status == "busy" {
			running++
		}
		pending += int64(clientui.PendingOf(counts, string(summary.ID)))
		if summary.Updated > activity {
			activity = summary.Updated
		}
	}
	return running, pending, activity
}

// relativeTime renders a Unix-millisecond timestamp as a relative interval
// ("just now", "5m", "3h", "2d" / "刚刚", "5分", "3小时", "2天") using the same
// catalog entries as the desktop sidebar at every age, never an absolute date.
func relativeTime(c *ui.Context, at int64) string {
	if at <= 0 {
		return "—"
	}
	delta := time.Since(time.UnixMilli(at))
	switch {
	case delta < time.Minute:
		return msg(c, "sidebar.time.justNow", nil)
	case delta < time.Hour:
		return msg(c, "sidebar.time.minutesAgo", map[string]any{"count": itoa(int(delta.Minutes()))})
	case delta < 24*time.Hour:
		return msg(c, "sidebar.time.hoursAgo", map[string]any{"count": itoa(int(delta.Hours()))})
	default:
		return msg(c, "sidebar.time.daysAgo", map[string]any{"count": itoa(int(delta.Hours() / 24))})
	}
}

// serverState copies one attached server's connection state.
func (m *Mobile) serverState(serverID string) (clientkit.State, bool) {
	server, err := m.core.Server(serverID)
	if err != nil {
		return "", false
	}
	return server.State(), true
}

// stateDotColor maps a connection state to the rail dot's color.
func stateDotColor(t *ui.Theme, state clientkit.State) ui.Color {
	switch state {
	case clientkit.StateLive:
		return t.Success
	case clientkit.StateConnecting, clientkit.StateAuthenticating, clientkit.StateSyncing, clientkit.StateDegraded:
		return t.Warning
	case clientkit.StateUnreachable, clientkit.StateServerOffline, clientkit.StateUnauthorized,
		clientkit.StateIncompatible, clientkit.StateTLSMismatch:
		return t.Danger
	}
	return t.TextMuted
}

// filterVisible reports whether a session's title matches the filter.
func filterVisible(needle, title string) bool {
	if needle == "" {
		return true
	}
	return strings.Contains(strings.ToLower(title), strings.ToLower(needle))
}
