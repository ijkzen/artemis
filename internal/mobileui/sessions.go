package mobileui

import (
	"context"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The project session list page (routeSessions): one workspace's root
// sessions, newest first. Per DESIGN.md:
//   - LAY-05, IA-09: the title, New session action, search field, and
//     non-blocking connection banner stay pinned above the scroll view; only
//     the session rows scroll (LAY-07: no horizontal or nested page scroll).
//   - LAY-01, SPC-03: one single column with 16-DIP page margins and a 640-DIP
//     max content width centered on wide viewports.
//   - TYP-01, TYP-06: three type sizes — 14 toolbar title, 16 body/controls,
//     13 secondary metadata/status — all scaled by TextScale and growing
//     rather than clipping at 200% text.
//   - LIST-01..05: rows are 52–64 DIP tall at default text and fully clickable,
//     with left-aligned title/metadata and the status ring at the trailing
//     edge; a long-press opens the row's bottom action sheet, and deletion
//     confirms in a named alert dialog with Cancel focused by default
//     (CPY-05, PERM-02).
//   - §5.3: five root sessions show initially; Show more pages by five, and an
//     active filter searches all of them and offers Clear search on no hits.

const (
	sessionListMaxWidth         float32 = 640
	sessionListPageSize                 = 5
	sessionSkeletonRows                 = 3
	sessionSkeletonDelay                = 300 * time.Millisecond
	sessionDeleteDialogMaxWidth float32 = 420
	settingsSheetMaxWidth       float32 = 480
	// sessionRowMenuPrefix namespaces row menus in menuFor so they never
	// collide with the "workspace:" menus.
	sessionRowMenuPrefix = "session-row:"
)

// sessionsView builds the session list page for one workspace from its route.
func (m *Mobile) sessionsView(c *ui.Context, workspaceID string) {
	t := c.Theme()
	wsID := clientcore.ParseID(workspaceID)
	server, _, ok := m.activeServer()
	var members []groupSession
	if ok {
		members = m.workspaceSessionRows(server, workspaceID)
	}
	backLabel := msg(c, "common.back", nil)
	newLabel := msg(c, "mobile.sessions.new", nil)
	newTooltip := newLabel
	if m.composer.sending {
		newTooltip = msg(c, "mobile.sessions.newSendingHint", nil)
	} else if !ok {
		newTooltip = msg(c, "shell.noServer", nil)
	}

	ui.Column(c.Key("sessions-page")).Fill().Background(t.Background).AlignItems(ui.Center).Children(func() {
		ui.Column(c.Key("sessions-top")).FillWidth().MaxWidth(sessionListMaxWidth).Children(func() {
			// The workspace name sits in the 48-DIP toolbar beside Back, in
			// the session header's shape (14 / 600, single line), instead of a
			// separate large-title row below the actions.
			ui.Row(c.Key("sessions-toolbar")).Height(48).FillWidth().Padding(0, clientui.Space16).Gap(4).
				AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border.Alpha(0.5)).Children(func() {
				if clientui.QuietIcon(c, "sessions-back", backLabel, backLabel, icons.ArrowLeft,
					clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
					m.popRoute()
				}
				ui.Text(c, m.workspaceName(c, server, wsID)).FontSize(14).FontWeight(600).
					Grow(1).SingleLine().MinWidth(48).Shrink(1).Role(ui.RoleHeading).Level(1)
				primaryBlocked := false
				primaryTip := newTooltip
				for _, w := range server.Workspaces() {
					if string(w.ID) == workspaceID && mobilePrimaryUnavailable(w) {
						primaryBlocked = true
						primaryTip = mobilePrimaryDisabledHint(w)
					}
				}
				if primaryBlocked {
					newLabel = primaryTip
				}
				add := clientui.QuietIcon(c, "sessions-new", newLabel, primaryTip, icons.Plus,
					clientui.QuietIconOptions{Density: clientui.DensityComfortable})
				// A send in flight holds the composer; a missing primary root
				// refuses new sessions with its reason in the tooltip.
				add.Disabled(m.composer.sending || !ok || primaryBlocked)
				if add.Clicked() {
					m.prepareMobileProjectDraft(workspaceID)
				}
			})
			ui.Column(c.Key("sessions-filter-bar")).FillWidth().
				Padding(clientui.Space4, clientui.Space16, clientui.Space8, clientui.Space16).Children(func() {
				clientui.SearchField(c, clientui.SearchFieldOptions{
					Key:         "session-filter",
					Query:       &m.filter,
					Label:       msg(c, "shell.filterSessions", nil),
					Placeholder: msg(c, "shell.searchSessions", nil),
					Density:     clientui.DensityComfortable,
					ClearLabel:  msg(c, "mobile.sessions.clearFilter", nil),
				})
			})
			if ok {
				m.sessionsConnectionBanner(c, server, len(members) > 0)
			}
		})

		scroll := ui.Scroll(c.Key("sessions-scroll")).Grow(1).FillWidth()
		if m.pullToRefresh(pullTargetSessions, scroll, &m.sessionsRefresh) {
			if ok {
				m.startPullRefresh(server, &m.sessionsRefresh)
			} else {
				m.sessionsRefresh.Refreshing = false
			}
		}
		scroll.Children(func() {
			ui.Column(c).FillWidth().AlignItems(ui.Center).Children(func() {
				_, _, bottomInset, _ := c.SafeArea()
				bottomPad := max(clientui.Space24, bottomInset)
				ui.Column(c.Key("sessions-content")).FillWidth().MaxWidth(sessionListMaxWidth).
					Padding(clientui.Space4, clientui.Space16, bottomPad, clientui.Space16).
					Gap(clientui.Space4).Children(func() {
					m.sessionsBody(c, server, ok, wsID, members)
				})
			})
		})
	})
}

// sessionsConnectionBanner renders the non-blocking connection strip above
// the scrollable rows (SHELL-02, STA 离线): cached sessions stay visible and
// tappable underneath, and recovery offers Reconnect (or Switch server for
// parked credential failures) rather than a full-screen error page.
func (m *Mobile) sessionsConnectionBanner(c *ui.Context, server *clientcore.ServerCore, hasCached bool) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	state := server.State()
	text := ""
	actionLabel := ""
	// actionKind: 0 none, 1 reconnect now, 2 resume from suspend, 3 switch server.
	actionKind := 0
	switch state {
	case clientkit.StateLive:
		return
	case clientkit.StateConnecting, clientkit.StateAuthenticating, clientkit.StateSyncing:
		if !hasCached {
			// Initial connect with no cached rows renders the loading body.
			return
		}
		text = msg(c, "mobile.sessions.reconnectingBanner", nil)
	case clientkit.StateSuspended:
		text = msg(c, "mobile.sessions.pausedBanner", nil)
		actionLabel = msg(c, "mobile.sessions.reconnect", nil)
		actionKind = 2
	case clientkit.StateUnauthorized, clientkit.StateIncompatible, clientkit.StateTLSMismatch, clientkit.StateRelayDenied:
		text = msg(c, "mobile.sessions.authBanner", nil)
		actionLabel = msg(c, "mobile.workspaces.switchServer", nil)
		actionKind = 3
	default:
		text = msg(c, "mobile.sessions.offlineBanner", nil)
		actionLabel = msg(c, "mobile.sessions.reconnect", nil)
		actionKind = 1
	}

	ui.Row(c.Key("sessions-conn-banner-wrap")).FillWidth().
		Padding(0, clientui.Space16, clientui.Space8, clientui.Space16).Children(func() {
		bar := ui.Column(c.Key("sessions-conn-banner")).FillWidth().
			Gap(clientui.Space8).Padding(clientui.Space8, clientui.Space12).
			Background(t.Surface).Radius(8).Role(ui.RoleStatus).Label(text)
		actionClicked := false
		renderAction := func() {
			actionBtn := clientui.TouchButton(c, clientui.TouchButtonOptions{
				Key: "sessions-conn-action", Label: actionLabel,
			})
			actionClicked = actionBtn.Clicked()
		}
		bar.Children(func() {
			iconColor := t.Warning
			if actionKind == 0 {
				iconColor = t.TextMuted
			}
			// Banner anatomy: the explanation takes the full width beside its
			// icon, and any action sits below aligned to the end so its label
			// never squeezes the message into a narrow column at any text size.
			ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(clientui.Space8).Children(func() {
				ui.Icon(c, icons.Info).FontSize(20).TextColor(iconColor).Shrink(0)
				ui.Text(c, text).FontSize(13 * scale).TextColor(t.Text).Grow(1).Basis(0).MinWidth(0).LineHeight(1.4)
			})
			if actionLabel != "" {
				ui.Row(c).FillWidth().Justify(ui.End).Children(renderAction)
			}
		})
		if actionClicked {
			switch actionKind {
			case 1:
				m.reconnectServer(server)
			case 2:
				go m.Resume()
			case 3:
				m.popToWorkspaces()
				m.switcherOpen = true
			}
		}
	})
}

// reconnectServer cuts reconnect backoff waits immediately and kicks a
// Connect off the UI thread so both parked and scheduled retries try now.
func (m *Mobile) reconnectServer(server *clientcore.ServerCore) {
	m.Foreground()
	go func() {
		if err := server.Connection().Connect(); err != nil {
			logf("reconnect the server: %v", err)
		}
	}()
}

// sessionsBody renders the scrollable area's state for the session list:
// no server, initial loading (skeleton after 300 ms), project empty, offline
// with nothing cached, filter with no match, or the paged session rows.
func (m *Mobile) sessionsBody(c *ui.Context, server *clientcore.ServerCore, ok bool, workspaceID clientcore.ID, members []groupSession) {
	if !ok {
		m.sessionsLoadingSince = time.Time{}
		m.sessionsNoServer(c)
		return
	}
	roots := rootSessions(members)
	needle := strings.TrimSpace(m.filter)
	visible := make([]groupSession, 0, len(roots))
	for _, session := range roots {
		label := session.Title
		if label == "" {
			label = msg(c, "shell.untitled", nil)
		}
		if filterVisible(needle, label) {
			visible = append(visible, session)
		}
	}

	if len(roots) == 0 {
		if m.sessionsInitialLoading(c, server.State()) {
			m.sessionsLoading(c)
			return
		}
		if server.State() != clientkit.StateLive && server.State() != clientkit.StateDegraded {
			m.sessionsOfflineEmpty(c, server)
			return
		}
		m.sessionsLoadingSince = time.Time{}
		m.sessionsEmpty(c, workspaceID)
		return
	}
	m.sessionsLoadingSince = time.Time{}

	if len(visible) == 0 {
		m.sessionsNoMatches(c, needle)
		return
	}

	workspaceKey := string(workspaceID)
	limit := m.sessionLimit(workspaceID)
	if needle != "" {
		// Filtering searches every session, not just the first page.
		limit = len(visible)
	}
	shown := visible
	if len(shown) > limit {
		shown = shown[:limit]
	}
	counts := clientui.PendingBySession(server, m.core)
	m.worktreeCreatingRows(c, server, workspaceKey)
	m.sessionTree(c, counts, visible, shown, 0)
	if len(visible) > limit {
		if clientui.QuietRow(c, "sessions-show-more", false, func() {
			ui.Text(c, msg(c, "sidebar.showMore", nil)).TextColor(c.Theme().TextMuted)
		}, clientui.QuietRowOptions{Density: clientui.DensityComfortable}).Clicked() {
			if m.sessionLimits == nil {
				m.sessionLimits = map[string]int{}
			}
			m.sessionLimits[workspaceKey] = limit + sessionListPageSize
		}
	}
}

// sessionsInitialLoading reports whether the server is still in its initial
// handshake/sync phases; any other state resets the 300 ms skeleton clock.
func (m *Mobile) sessionsInitialLoading(c *ui.Context, state clientkit.State) bool {
	switch state {
	case clientkit.StateConnecting, clientkit.StateAuthenticating, clientkit.StateSyncing:
		return true
	}
	m.sessionsLoadingSince = time.Time{}
	return false
}

// sessionsLoading renders what the page is waiting for immediately and, only
// after 300 ms (PERF-04, STA-02), skeleton rows the height of real rows with no
// looping shimmer (MOT-05).
func (m *Mobile) sessionsLoading(c *ui.Context) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	now := c.Now()
	if m.sessionsLoadingSince.IsZero() {
		m.sessionsLoadingSince = now
	}
	elapsed := now.Sub(m.sessionsLoadingSince)
	ui.Column(c.Key("sessions-loading")).FillWidth().Padding(clientui.Space8, 0).
		Gap(clientui.Space8).Children(func() {
		ui.Text(c, msg(c, "mobile.sessions.loadingBody", nil)).FontSize(16 * scale).
			TextColor(t.TextMuted).Role(ui.RoleStatus)
		if elapsed >= sessionSkeletonDelay {
			loadingLabel := msg(c, "mobile.sessions.loadingBody", nil)
			ui.Column(c.Key("session-skeleton-group")).FillWidth().Gap(clientui.Space4).
				Role(ui.RoleGroup).Label(loadingLabel).Children(func() {
				for i := 0; i < sessionSkeletonRows; i++ {
					ui.Row(c.Key("session-skeleton-"+itoa(i))).FillWidth().Height(clientui.Space56).
						AlignItems(ui.Center).Gap(clientui.Space8).Padding(0, clientui.Space12).Children(func() {
						ui.Box(c).Width(clientui.Space20).Height(clientui.Space20).Radius(4).Background(t.SurfacePressed)
						ui.Column(c).Grow(1).Gap(clientui.Space4).Children(func() {
							ui.Box(c).Width(144).Height(14).Radius(4).Background(t.SurfacePressed)
							ui.Box(c).Width(88).Height(12).Radius(4).Background(t.SurfacePressed)
						})
					})
				}
			})
		}
	})
	if elapsed < sessionSkeletonDelay {
		c.After(sessionSkeletonDelay - elapsed)
	}
}

// sessionsNoServer is the unattached state: explanation plus the action that
// returns to the server/project list where a server can be chosen (IA-03).
func (m *Mobile) sessionsNoServer(c *ui.Context) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	ui.Column(c.Key("sessions-no-server")).FillWidth().Padding(clientui.Space24, 0).
		Gap(clientui.Space16).AlignItems(ui.Start).Children(func() {
		ui.Text(c, msg(c, "mobile.sessions.noServerBody", nil)).FontSize(16 * scale).TextColor(t.TextMuted)
		if clientui.TouchButton(c, clientui.TouchButtonOptions{
			Key: "sessions-choose-server", Label: msg(c, "mobile.sessions.chooseServer", nil), Primary: true,
		}).Clicked() {
			m.popToWorkspaces()
		}
	})
}

// sessionsEmpty is the empty project/task list's explanation (LIST-06).
// Per user decision (2026-12-26) it carries no content-area New session CTA
// button: creating uses the top bar's single New session (+) action.
func (m *Mobile) sessionsEmpty(c *ui.Context, workspaceID clientcore.ID) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	body := msg(c, "mobile.sessions.emptyProjectBody", nil)
	if clientcore.IsLooseWorkspace(workspaceID) {
		body = msg(c, "mobile.sessions.emptyTasksBody", nil)
	}
	ui.Column(c.Key("sessions-empty")).FillWidth().Padding(clientui.Space24, 0).
		AlignItems(ui.Start).Children(func() {
		ui.Text(c, body).FontSize(16 * scale).TextColor(t.TextMuted).MaxLines(3)
	})
}

// sessionsOfflineEmpty is the list shown when the server is unreachable and
// no cached session exists for this project: it never claims the project has
// no sessions (STA 离线 / 数据过期) and leads with Reconnect.
func (m *Mobile) sessionsOfflineEmpty(c *ui.Context, server *clientcore.ServerCore) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	ui.Column(c.Key("sessions-offline-empty")).FillWidth().Padding(clientui.Space24, 0).
		Gap(clientui.Space16).AlignItems(ui.Start).Children(func() {
		ui.Text(c, msg(c, "mobile.sessions.offlineEmptyBody", nil)).FontSize(16 * scale).TextColor(t.TextMuted)
		if clientui.TouchButton(c, clientui.TouchButtonOptions{
			Key: "sessions-offline-reconnect", Label: msg(c, "mobile.sessions.reconnect", nil), Primary: true,
		}).Clicked() {
			m.reconnectServer(server)
		}
	})
}

// sessionsNoMatches is the filtered-empty state: it names the query that
// matched nothing and offers Clear search rather than claiming the project
// has no sessions (§5.3, LIST-06).
func (m *Mobile) sessionsNoMatches(c *ui.Context, query string) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	ui.Column(c.Key("sessions-no-matches")).FillWidth().Padding(clientui.Space24, 0).
		Gap(clientui.Space16).AlignItems(ui.Start).Children(func() {
		ui.Text(c, msg(c, "mobile.sessions.noMatches", map[string]any{"query": clampRunes(query, 40)})).
			FontSize(16 * scale).TextColor(t.TextMuted).MaxLines(3)
		if clientui.TouchButton(c, clientui.TouchButtonOptions{
			Key: "sessions-clear-filter", Label: msg(c, "sidebar.clearSearch", nil), Primary: true,
		}).Clicked() {
			m.filter = ""
		}
	})
}

// sessionLimit is one project's current page limit (default five, §5.3).
func (m *Mobile) sessionLimit(workspaceID clientcore.ID) int {
	limit := m.sessionLimits[string(workspaceID)]
	if limit < sessionListPageSize {
		return sessionListPageSize
	}
	return limit
}

// workspaceName is a workspace's display name, falling back to the localized
// Project label when the list has not synced yet (CPY-01). The loose-task
// workspace uses its Tasks section name, since it is not one of the projects.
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
	return msg(c, "mobile.sessions.project", nil)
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
	// Unread reports the server's unread marker: the newest completion the
	// user has not opened.
	Unread   bool
	worktree bool
}

// workspaceSessionRows collects one workspace's root sessions with the first
// message's excerpt standing in until the generated title arrives.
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
			Unread:    clientui.SessionUnread(summary),
			worktree:  summary.WorktreeRoot.Or("") != "",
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

// sessionTree builds the list's session rows from the shown roots so a
// session renders exactly once.
func (m *Mobile) sessionTree(c *ui.Context, counts map[string]int, members, sessions []groupSession, depth int) {
	for _, session := range sessions {
		m.sessionRow(c, counts, session, depth)
		m.sessionTree(c, counts, members, childrenOf(members, session.ID), depth+1)
	}
}

// sessionRow builds one touch session row: left-aligned title and metadata,
// status by shape and words at the trailing edge, and its action sheet from
// long-press (LIST-01..05). Rename opens the shared rename sheet, never an
// inline row editor that shifts the list under the finger.
func (m *Mobile) sessionRow(c *ui.Context, counts map[string]int, session groupSession, depth int) {
	label := session.Title
	if label == "" {
		label = msg(c, "shell.untitled", nil)
	}
	row := clientui.SessionRow(c, clientui.SessionRowOptions{
		Key: session.ID, Title: label, Status: session.Status,
		RelativeTime: relativeTime(c, session.Updated), Depth: depth,
		Pending: clientui.PendingOf(counts, session.ID), Density: clientui.DensityComfortable,
		Unread:         session.Unread,
		TrailingStatus: true, Worktree: session.worktree,
		OnOpen:      func() { m.selectSession(session.workspace, session.ID) },
		OnLongPress: func() { m.openRowMenu(session.ID) },
	})
	// Hardware-keyboard parity with long-press (LIST-04): Shift+F10 or the
	// context-menu key opens the same bottom action sheet.
	if row.Shortcut(ui.Shift, ui.KeyF10) || row.Shortcut(0, ui.KeyContextMenu) {
		m.openRowMenu(session.ID)
	}
}

// sessionRowActions builds the trailing 44×44 menu button for the tablet
// sidebar's session rows; it carries the full row title in its accessible name.
func (m *Mobile) sessionRowActions(c *ui.Context, id, title string) func() {
	return func() {
		actionsLabel := msg(c, "mobile.sessions.actions", map[string]any{"title": title})
		if clientui.QuietIcon(c, "ses-more-"+id, actionsLabel, actionsLabel, icons.Ellipsis,
			clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
			m.openRowMenu(id)
		}
	}
}

// openRowMenu opens one session row's bottom action sheet.
func (m *Mobile) openRowMenu(id string) {
	m.menuFor = sessionRowMenuPrefix + id
	m.actionSheetOpen = true
}

// rowActionSheet is one session row's action sheet: Rename session, and
// Delete session — disabled with its reason stated when the session (or a
// child) is running, because the server refuses busy deletes (IA-08, STA-05,
// LIST-05). It is rendered once at the shell root and ignores every other
// owner of menuFor / actionSheetOpen.
func (m *Mobile) rowActionSheet(c *ui.Context) {
	target := m.menuFor
	id, isRow := strings.CutPrefix(target, sessionRowMenuPrefix)
	if !isRow || id == "" {
		return
	}
	if !m.actionSheetOpen {
		m.menuFor = ""
		return
	}
	rawTitle := m.rowTitle(id)
	title := rawTitle
	if title == "" {
		title = msg(c, "shell.untitled", nil)
	}
	busy := m.sessionBusy(id)
	dir := m.sessionDirectory(id)
	sheetOpts := clientui.MobileActionSheetOptions{Title: title}
	if busy {
		sheetOpts.Message = msg(c, "sidebar.deleteBusy", nil)
	}
	dirAction := clientui.MobileAction{
		Label:    msg(c, "sidebar.copySessionDirectory", nil),
		Disabled: dir == "",
		OnTap:    func() { m.copyRowText(c, dir) },
	}
	if dir == "" {
		// Touch has no hover tooltip, so the disabled reason sits on the row
		// itself (STA-05).
		dirAction.Hint = msg(c, "sidebar.noSessionDirectory", nil)
	}
	clientui.MobileActionSheet(c, &m.actionSheetOpen, sheetOpts,
		clientui.MobileAction{
			Label: msg(c, "sidebar.renameSession", nil),
			OnTap: func() { m.beginRename(id, rawTitle) },
		},
		clientui.MobileAction{
			Label: msg(c, "sidebar.viewFiles", nil),
			OnTap: func() { m.openSessionFiles(id) },
		},
		clientui.MobileAction{
			Label: msg(c, "sidebar.copySessionID", nil),
			OnTap: func() { m.copyRowText(c, id) },
		},
		dirAction,
		clientui.MobileAction{
			Label:       msg(c, "mobile.sessions.delete", nil),
			Destructive: true,
			Disabled:    busy,
			OnTap:       func() { m.beginDeleteSession(id) },
		},
	)
	if !m.actionSheetOpen && m.menuFor == target {
		// The sheet went away by a tap outside, drag, or Escape.
		m.menuFor = ""
	}
}

// sessionStatus looks up one listed session's current summary status.
func (m *Mobile) sessionStatus(id string) string {
	server, _, ok := m.activeServer()
	if !ok {
		return ""
	}
	for _, summary := range server.Summaries() {
		if string(summary.ID) == id {
			return string(summary.Status)
		}
	}
	return ""
}

// sessionBusy reports whether a session or its active projection is running,
// so a session that started running while its dialog was open also blocks
// deletion (matching the desktop's busy-delete guard).
func (m *Mobile) sessionBusy(id string) bool {
	if m.sessionStatus(id) == "busy" {
		return true
	}
	server, _, ok := m.activeServer()
	if !ok {
		return false
	}
	proj, ok := server.Session(clientcore.ParseID(id))
	return ok && string(proj.Session.Status) == "busy"
}

// sessionDirectory looks up one listed session's working directory on the
// active server, so the row's copy action reads the latest summary.
func (m *Mobile) sessionDirectory(id string) string {
	server, _, ok := m.activeServer()
	if !ok {
		return ""
	}
	for _, summary := range server.Summaries() {
		if string(summary.ID) == id {
			return summary.Directory
		}
	}
	return ""
}

// openSessionFiles is the row's view-files action: it opens the session
// (the desktop's view-files selects the row's session first) and shows the
// panel's Files tab.
func (m *Mobile) openSessionFiles(id string) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	for _, summary := range server.Summaries() {
		if string(summary.ID) != id {
			continue
		}
		m.clearMenu()
		if !m.activeSessionIs(id) {
			m.selectSession(string(summary.WorkspaceID), id)
		}
		m.mu.Lock()
		m.filesPanelRoot = ""
		m.mu.Unlock()
		m.openPanelTab(mobilePanelTabFiles)
		return
	}
}

// copyRowText writes a row action's value to the clipboard and queues a
// success or failure toast (DESIGN.md §5.2: a copy must give feedback). The
// clipboard callback runs off the UI thread, so it records the toast under mu
// and the next view frame presents it.
func (m *Mobile) copyRowText(c *ui.Context, text string) {
	if text == "" {
		return
	}
	c.WriteClipboardThen(text, func(err error) {
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if err != nil {
				logf("copy to the clipboard: %v", err)
				m.pendingToast = &ui.Toast{
					Title: msgNow("sidebar.copyFailed", map[string]any{"error": err.Error()}),
					Type:  "error",
				}
				return
			}
			m.pendingToast = &ui.Toast{Title: msgNow("sidebar.copied", nil), Type: "success"}
		})
	})
}

// rawSessionTitle is the server's own title for a session, without the
// provisional first-message hint.
func (m *Mobile) rawSessionTitle(id string) string {
	server, _, ok := m.activeServer()
	if !ok {
		return ""
	}
	for _, summary := range server.Summaries() {
		if string(summary.ID) == id {
			return summary.Title
		}
	}
	return ""
}

// rowTitle is one listed session's display title, resolved on the active
// server: the generated title or the first message's excerpt. It feeds the
// same summary title to sessionRowTitle that the row itself renders, so the
// row, its action sheet, and its delete dialog name the same object.
func (m *Mobile) rowTitle(id string) string {
	server, _, ok := m.activeServer()
	if !ok {
		return ""
	}
	return m.sessionRowTitle(server, id, m.rawSessionTitle(id))
}

// renameSessionSheet edits one session's title in a content-sized bottom
// sheet, keeping the list's geometry unchanged and giving the input a
// visible label, 44-DIP minimum height, Enter/Escape keys, and a safe Cancel
// (IA-06, TYP-06, A11Y-03).
func (m *Mobile) renameSessionSheet(c *ui.Context) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	title := msg(c, "mobile.sessions.rename", nil)
	emptyDraft := strings.TrimSpace(m.renameDraft) == ""
	saveTooltip := ""
	if emptyDraft {
		saveTooltip = msg(c, "mobile.sessions.titleRequiredHint", nil)
	}
	saveLabel := msg(c, "mobile.sessions.applyRename", nil)
	if m.sessionRenameBusy {
		saveLabel = msg(c, "mobile.sessions.renaming", nil)
	}
	clientui.MobileSheet(c, &m.sessionRenameOpen, clientui.MobileSheetOptions{
		FitContent: true,
		MaxDetent:  0.9,
		MaxWidth:   settingsSheetMaxWidth,
		Label:      title,
	}, func() {
		ui.Column(c.Key("session-rename-sheet")).FillWidth().
			Padding(clientui.Space4, clientui.Space16, clientui.Space16, clientui.Space16).
			Gap(clientui.Space12).Children(func() {
			ui.Text(c, title).FontSize(20 * scale).FontWeight(600).Role(ui.RoleHeading).Level(2)
			clientui.SettingsField(c, msg(c, "mobile.sessions.title", nil), func() {
				input := ui.TextInput(c.Key("session-rename-input"), &m.renameDraft).
					FillWidth().MinHeight(44).Padding(clientui.Space4, clientui.Space12).Radius(6).
					FontSize(16 * scale).Placeholder(msg(c, "mobile.sessions.title", nil)).
					Label(msg(c, "mobile.sessions.title", nil)).AutoFocus().
					Disabled(m.sessionRenameBusy).
					OnTextKey(func(k ui.TextKey) bool {
						switch k.Key {
						case ui.KeyEnter:
							m.applyRename(m.renameID)
							return true
						case ui.KeyEscape:
							m.cancelRename()
							return true
						}
						return false
					})
				if input.Changed() && m.sessionRenameErr != "" {
					m.sessionRenameErr = ""
				}
			})
			if m.sessionRenameErr != "" {
				ui.Text(c, m.sessionRenameErr).FontSize(13 * scale).TextColor(t.Danger).
					LineHeight(1.5).Role(ui.RoleAlert)
			}
			renderButtons := func(fillWidth bool) {
				cancelBtn := clientui.TouchButton(c, clientui.TouchButtonOptions{
					Key: "session-rename-cancel", Label: msg(c, "common.cancel", nil),
					Disabled: m.sessionRenameBusy,
				})
				saveBtn := clientui.TouchButton(c, clientui.TouchButtonOptions{
					Key: "session-rename-save", Label: saveLabel,
					Primary: true, Disabled: emptyDraft || m.sessionRenameBusy, Tooltip: saveTooltip,
				})
				if fillWidth {
					cancelBtn.FillWidth()
					saveBtn.FillWidth()
				}
				if cancelBtn.Clicked() {
					m.cancelRename()
				}
				if saveBtn.Clicked() {
					m.applyRename(m.renameID)
				}
			}
			if scale > 1.25 {
				ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
					renderButtons(true)
				})
			} else {
				ui.Row(c).FillWidth().Justify(ui.End).Gap(clientui.Space8).Children(func() {
					renderButtons(false)
				})
			}
		})
	})
	if !m.sessionRenameOpen && m.renameID != "" {
		// The sheet went away by a drag, a tap outside, or Escape.
		m.cancelRename()
	}
}

// removeSessionSheet confirms one session's deletion in an alert dialog
// naming the session and what is lost (CPY-05). Cancel takes initial focus
// (PERM-02), Delete is blocked while the session is busy, and a refused
// delete stays in the dialog with what failed, why, and what to try next
// (CPY-04, STA 错误).
func (m *Mobile) removeSessionSheet(c *ui.Context) {
	t := c.Theme()
	ui.Overlay(c, func() {
		id := m.deleteSessionID
		if id == "" {
			return
		}
		name := m.rowTitle(id)
		if name == "" {
			name = msg(c, "shell.untitled", nil)
		}
		title := msg(c, "sidebar.deleteSessionTitle", map[string]any{"title": clampRunes(name, 32)})
		bodyText := msg(c, "sidebar.deleteSessionBody", nil)
		busy := m.sessionBusy(id)
		scale := clientui.TextScale(c)
		winW, winH := c.Size()
		maxPanelH := winH - clientui.Space64
		open := true
		cancelTap, confirmTap := false, false
		busyTooltip := ""
		if busy {
			busyTooltip = msg(c, "sidebar.deleteBusy", nil)
		}
		confirmLabel := msg(c, "mobile.sessions.delete", nil)
		if m.deleteBusy {
			confirmLabel = msg(c, "mobile.sessions.deleting", nil)
		}
		panel, dismissed := clientui.Modal(c, "session-remove", open, func() {
			// Bound the message body by the measured header and footer rather
			// than flex shrink alone, as workspaceManagementSheet does: at
			// default and 200% text the whole irreversibility sentence fits,
			// and on tiny viewports only the body scrolls while Cancel/Delete
			// stay pinned below (A11Y-06, LAY-05, CPY-05).
			header := ui.Column(c).FillWidth().Children(func() {
				ui.Text(c, title).FontSize(20 * scale).FontWeight(600).LineHeight(1.3)
			})
			headerH := header.LayoutBounds().H
			footerH := m.deleteFooterH
			if footerH <= 0 {
				footerH = 72 * scale
			}
			// Chrome budget: panel's 32pt vertical padding + Modal's inner
			// wrapper's two 12pt gaps + 16pt safety margin.
			bodyCap := max(80, maxPanelH-headerH-footerH-72)
			ui.Scroll(c.Key("session-remove-body")).FillWidth().MaxHeight(bodyCap).Children(func() {
				ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
					ui.Text(c, bodyText).FontSize(16 * scale).TextColor(t.TextMuted).LineHeight(1.5)
					if busy {
						ui.Text(c, msg(c, "sidebar.deleteBusy", nil)).FontSize(13 * scale).
							TextColor(t.Warning).Role(ui.RoleStatus)
					}
					if m.deleteErr != "" {
						ui.Text(c, msg(c, "mobile.sessions.deleteFailed", map[string]any{
							"name":   clampRunes(name, 48),
							"reason": clampRunes(m.deleteErr, 120),
						})).FontSize(13 * scale).TextColor(t.Danger).Role(ui.RoleAlert)
					}
				})
			})
			footer := ui.Column(c).FillWidth().Children(func() {
				renderButtons := func(fillWidth bool) {
					cancelBtn := clientui.TouchButton(c, clientui.TouchButtonOptions{
						Key: "session-remove-cancel", Label: msg(c, "common.cancel", nil), AutoFocus: true,
					})
					confirmBtn := clientui.TouchButton(c, clientui.TouchButtonOptions{
						Key: "session-remove-confirm", Label: confirmLabel,
						Destructive: true, Disabled: busy || m.deleteBusy, Tooltip: busyTooltip,
					})
					if fillWidth {
						cancelBtn.FillWidth()
						confirmBtn.FillWidth()
					}
					cancelTap = cancelBtn.Clicked()
					confirmTap = confirmBtn.Clicked()
				}
				if scale > 1.25 {
					ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
						renderButtons(true)
					})
				} else {
					ui.Row(c).FillWidth().Justify(ui.End).AlignItems(ui.Center).
						Gap(clientui.Space8).Children(func() {
						renderButtons(false)
					})
				}
			})
			if h := footer.LayoutBounds().H; h > 0 && h != m.deleteFooterH {
				m.deleteFooterH = h
				c.AnimationFrame()
			}
		})
		dialogWidth := min(winW-clientui.Space32, sessionDeleteDialogMaxWidth)
		panel.Role(ui.RoleAlertDialog).Label(title).Width(dialogWidth).
			MaxWidth(dialogWidth).MaxHeight(maxPanelH).Padding(clientui.Space16).Radius(12)
		if dismissed || cancelTap || !open {
			m.closeDeleteDialog()
			return
		}
		if confirmTap {
			m.deleteSession(id)
		}
	})
}

// beginDeleteSession opens the named confirmation for one session.
func (m *Mobile) beginDeleteSession(id string) {
	if id == "" {
		return
	}
	m.deleteSessionID = id
	m.deleteErr = ""
	m.deleteBusy = false
	m.menuFor = ""
	m.actionSheetOpen = false
}

// closeDeleteDialog dismisses the delete confirmation without deleting.
func (m *Mobile) closeDeleteDialog() {
	m.deleteSessionID = ""
	m.deleteErr = ""
	m.deleteBusy = false
}

// clearMenu closes any open menu or action sheet, wherever it lives.
func (m *Mobile) clearMenu() {
	m.menuFor = ""
	m.actionSheetOpen = false
}

// beginRename opens the rename sheet with the session's title as the draft.
func (m *Mobile) beginRename(id, title string) {
	m.clearMenu()
	m.sessionRenameOpen = true
	m.renameID = id
	m.renameDraft = title
	m.sessionRenameBusy = false
	m.sessionRenameErr = ""
}

// cancelRename closes the rename sheet without applying it.
func (m *Mobile) cancelRename() {
	m.sessionRenameOpen = false
	m.renameID = ""
	m.renameDraft = ""
	m.sessionRenameBusy = false
	m.sessionRenameErr = ""
}

// applyRename sends the draft as the session's new title and closes the
// sheet once the server accepts it. Blank or unchanged titles close without a
// write; a refused rename keeps the sheet open with what failed and why so
// the user can retry or cancel (CPY-04, STA-04, SET-05).
func (m *Mobile) applyRename(id string) {
	title := strings.TrimSpace(m.renameDraft)
	if id == "" || title == "" || m.sessionRenameBusy {
		return
	}
	if title == strings.TrimSpace(m.rawSessionTitle(id)) {
		m.cancelRename()
		return
	}
	server, _, ok := m.activeServer()
	if !ok {
		m.sessionRenameErr = msgNow("shell.noServer", nil)
		return
	}
	m.sessionRenameBusy = true
	m.sessionRenameErr = ""
	go func() {
		_, err := server.Connection().UpdateSession(context.Background(),
			clientcore.ParseID(id), clientcore.UpdateSessionTitle(title))
		m.onMain(func() {
			if m.renameID != id {
				// The sheet was dismissed or retargeted while in flight.
				return
			}
			m.sessionRenameBusy = false
			if err != nil {
				logf("rename the session: %v", err)
				name := m.rowTitle(id)
				if name == "" {
					name = msgNow("shell.untitled", nil)
				}
				m.sessionRenameErr = msgNow("mobile.sessions.renameFailed", map[string]any{
					"name":   clampRunes(name, 32),
					"reason": clampRunes(err.Error(), 120),
				})
				return
			}
			m.cancelRename()
		})
	}()
}

// deleteSession deletes one session off the UI thread after confirmation. On
// failure the dialog stays open with the reason and a working retry; on
// success it closes, and an open session page for that ID leaves the page.
func (m *Mobile) deleteSession(id string) {
	if id == "" || m.deleteBusy {
		return
	}
	server, _, ok := m.activeServer()
	if !ok {
		m.deleteErr = msgNow("shell.noServer", nil)
		return
	}
	m.deleteBusy = true
	m.deleteErr = ""
	m.clearMenu()
	go func() {
		err := server.Connection().DeleteSession(context.Background(), clientcore.ParseID(id))
		m.onMain(func() {
			if m.deleteSessionID != id {
				// The user already dismissed or switched dialogs while the
				// request was in flight.
				return
			}
			m.deleteBusy = false
			if err != nil {
				logf("delete the session: %v", err)
				m.deleteErr = err.Error()
				return
			}
			m.deleteSessionID = ""
			delete(m.titleHints, id)
			// Pop every stacked route to the deleted session: reselecting a
			// sidebar row can stack another route for the same session below.
			// Leave the deleted session's page on the UI thread via queue.
			if m.activeSessionIs(id) {
				m.queueSessionsNav("back", sessionsRootPath)
			}
		})
	}()
}

// clampRunes bounds s to n runes with an ellipsis so interpolated user or
// server strings cannot blow out dialog titles or error lines.
func clampRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 1 {
		return string(r[:n])
	}
	return string(r[:n-1]) + "…"
}
