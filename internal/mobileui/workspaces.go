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

// The workspaces page: the server switcher on top, then one card per
// workspace — its root, its running sessions, its pending approvals, and its
// last activity.

// workspacesView builds the workspace list page.
func (m *Mobile) workspacesView(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("workspaces-page")).Fill().Background(t.Background).Children(func() {
		m.workspacesHeader(c)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(12, 16).Gap(12).FillWidth().Children(func() {
				server, _, ok := m.activeServer()
				if !ok {
					ui.Text(c, msg(c, "shell.noServer", nil)).TextColor(t.TextMuted)
					return
				}
				counts := clientui.PendingBySession(server, m.core)
				workspaces := server.Workspaces()
				if len(workspaces) == 0 {
					ui.Text(c, msg(c, "mobile.workspaces.none", nil)).TextColor(t.TextMuted)
				}
				for _, workspace := range workspaces {
					workspace := workspace
					m.workspaceCard(c, server, counts, workspace)
				}
				m.tasksCard(c, server, counts)
			})
		})
		m.switcherSheet(c)
		m.workspaceManagementSheet(c)
	})
}

// workspacesHeader is the page's header and server-switcher button.
func (m *Mobile) workspacesHeader(c *ui.Context) {
	t := c.Theme()
	ui.Row(c.Key("workspaces-header")).Height(pageHeaderHeight).Padding(0, 16).Gap(8).
		AlignItems(ui.Center).
		BorderWidth(0, 0, 1, 0).BorderColor(t.Border).
		Children(func() {
			ui.Text(c, "Artemis").Bold()
			if ui.Button(c, msg(c, "shell.addProject", nil)).Label(msg(c, "shell.addProject", nil)).Clicked() {
				m.openWorkspaceEditor("register", clientcore.Workspace{})
			}
			if m.switcherOpen {
				if ui.Button(c, msg(c, "mobile.workspaces.switchServer", nil)).
					Label(msg(c, "mobile.workspaces.closeSwitcher", nil)).Clicked() {
					m.switcherOpen = false
				}
			} else if ui.Button(c, msg(c, "mobile.workspaces.switchServer", nil)).
				Label(msg(c, "mobile.workspaces.openSwitcher", nil)).Clicked() {
				m.switcherOpen = true
			}
		})
}

// switcherSheet lists the attached servers: name, link type, status, and
// pending count. The active one is marked; tapping another switches.
func (m *Mobile) switcherSheet(c *ui.Context) {
	if !m.switcherOpen {
		return
	}
	t := c.Theme()
	ui.Overlay(c, func() {
		back := ui.Box(c.Key("switcher-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(ui.RGBA(0, 0, 0, 0.4)).Modal().Transition(clientui.BackdropTransition())
		card := ui.Column(c.Key("switcher-card")).MaxWidth(360).MaxHeight(480).
			Padding(12, 16).Gap(8).Background(t.Background).Radius(10).
			Role(ui.RoleAlertDialog).Label(msg(c, "mobile.workspaces.switcher", nil)).
			Transition(clientui.DialogTransition())
		card.Children(func() {
			ui.Row(c).AlignItems(ui.Center).Children(func() {
				ui.Text(c, msg(c, "mobile.workspaces.servers", nil)).Bold()
				ui.Spacer(c)
				if ui.Button(c, "").Label(msg(c, "mobile.workspaces.close", nil)).Children(func() {
					ui.Icon(c, icons.Close)
				}).Clicked() {
					m.switcherOpen = false
				}
			})
			for _, serverID := range m.core.Servers() {
				serverID := serverID
				m.switcherRow(c, serverID)
			}
		})
		card.AttachTo(back, ui.AnchorCenter, ui.AnchorCenter)
	})
}

// switcherRow is one server's row in the switcher.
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
	button := ui.Button(c, "").Label(msg(c, "mobile.serverRow", map[string]any{
		"name": m.serverDisplayName(serverID), "link": link, "state": string(state),
	})).FillWidth().Padding(8, 12)
	if active {
		button.Background(t.SurfacePressed)
	}
	button.Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Gap(2).Children(func() {
				ui.Text(c, m.serverDisplayName(serverID)).Bold()
				ui.Text(c, link+" · "+string(state)).TextColor(t.TextMuted).FontSize(12)
			})
			ui.Spacer(c)
			ui.Box(c).Width(8).Height(8).Radius(4).Background(stateDotColor(t, state))
			if pending > 0 {
				ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(2, 8).Background(t.SurfacePressed).Radius(10).
					Role(ui.RoleStatus).Label(msg(c, "mobile.pending", map[string]any{"count": pending})).Children(func() {
					ui.Box(c).Width(6).Height(6).Radius(3).Background(t.Warning)
					ui.Text(c, itoa(pending)).FontSize(12)
				})
			}
		})
	})
	if button.Clicked() {
		m.switcherOpen = false
		m.selectServer(serverID)
	}
}

// workspaceCard is one workspace's card: name, root, running sessions,
// pending approvals, and last activity. Tapping it opens the session list.
func (m *Mobile) workspaceCard(c *ui.Context, server *clientcore.ServerCore, counts map[string]int, workspace clientcore.Workspace) {
	t := c.Theme()
	running, pending, activity := workspaceStats(server, counts, workspace)
	access := msg(c, "mobile.workspaces.access", map[string]any{"name": workspace.Name})
	ui.Column(c.Key("workspace-card-" + string(workspace.ID))).FillWidth().Background(t.Surface).Children(func() {
		button := ui.Button(c, "").Label(access).FillWidth().Padding(12, 16)
		button.Children(func() {
			ui.Column(c).Gap(8).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, workspace.Name).Bold()
					ui.Spacer(c)
					if running > 0 {
						ui.Text(c, msg(c, "mobile.workspaces.running",
							map[string]any{"count": int(running)})).TextColor(t.Warning).FontSize(12)
					}
					if pending > 0 {
						ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(2, 8).Background(t.SurfacePressed).Radius(10).
							Role(ui.RoleStatus).Label(msg(c, "mobile.pending", map[string]any{"count": int(pending)})).Children(func() {
							ui.Box(c).Width(6).Height(6).Radius(3).Background(t.Warning)
							ui.Text(c, itoa(int(pending))).FontSize(12)
						})
					}
				})
				ui.Text(c, workspace.Root).TextColor(t.TextMuted).FontSize(12)
				ui.Text(c, msg(c, "mobile.workspaces.lastActivity",
					map[string]any{"time": relativeTime(c, activity)})).TextColor(t.TextMuted).FontSize(12)
			})
		})
		if button.Clicked() {
			m.pushRoute(route{kind: routeSessions, workspace: workspace.ID})
		}
		if ui.Button(c, msg(c, "common.manage", nil)).Label(msg(c, "mobile.workspaces.manage",
			map[string]any{"name": workspace.Name})).Clicked() {
			m.openWorkspaceEditor("overview", workspace)
		}
	})
}

// tasksCard is the loose-task entry on the workspaces page: a projectless
// card that opens the loose-task session list. It has no management action,
// because the workspace belongs to the server.
func (m *Mobile) tasksCard(c *ui.Context, server *clientcore.ServerCore, counts map[string]int) {
	t := c.Theme()
	looseID := clientcore.LooseWorkspaceID
	running, pending, activity := workspaceStatsFor(server, counts, looseID, 0)
	name := msg(c, "sidebar.tasks", nil)
	ui.Column(c.Key("tasks-card")).FillWidth().Background(t.Surface).Children(func() {
		button := ui.Button(c, "").Label(name).
			FillWidth().Padding(12, 16)
		button.Children(func() {
			ui.Column(c).Gap(8).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, name).Bold()
					ui.Spacer(c)
					if running > 0 {
						ui.Text(c, msg(c, "mobile.workspaces.running",
							map[string]any{"count": int(running)})).TextColor(t.Warning).FontSize(12)
					}
					if pending > 0 {
						ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(2, 8).Background(t.SurfacePressed).Radius(10).
							Role(ui.RoleStatus).Label(msg(c, "mobile.pending", map[string]any{"count": int(pending)})).Children(func() {
							ui.Box(c).Width(6).Height(6).Radius(3).Background(t.Warning)
							ui.Text(c, itoa(int(pending))).FontSize(12)
						})
					}
				})
				ui.Text(c, msg(c, "mobile.tasks.hint", nil)).TextColor(t.TextMuted).FontSize(12)
				if activity > 0 {
					ui.Text(c, msg(c, "mobile.workspaces.lastActivity",
						map[string]any{"time": relativeTime(c, activity)})).TextColor(t.TextMuted).FontSize(12)
				}
			})
		})
		if button.Clicked() {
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

// relativeTime renders a Unix-millisecond timestamp as "just now", "5m",
// "3h", or a date. The date keeps the locale's own order; the short forms
// come from the catalog.
func relativeTime(c *ui.Context, at int64) string {
	if at <= 0 {
		return "—"
	}
	delta := time.Since(time.UnixMilli(at))
	switch {
	case delta < time.Minute:
		return msg(c, "mobile.time.justNow", nil)
	case delta < time.Hour:
		return msg(c, "mobile.time.minutesAgo", map[string]any{"count": int(delta.Minutes())})
	case delta < 24*time.Hour:
		return msg(c, "mobile.time.hoursAgo", map[string]any{"count": int(delta.Hours())})
	}
	if strings.HasPrefix(c.Locale(), "zh") {
		return time.UnixMilli(at).Format("1月2日")
	}
	return time.UnixMilli(at).Format("Jan 2")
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

// todoStatusText is a todo's status in the user's words.
func todoStatusText(c *ui.Context, status string) string {
	switch status {
	case "in_progress":
		return msg(c, "shell.todo.inProgress", nil)
	case "completed":
		return msg(c, "shell.todo.completed", nil)
	case "cancelled":
		return msg(c, "shell.todo.cancelled", nil)
	case "pending":
		return msg(c, "shell.todo.pending", nil)
	}
	return status
}
