package ui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/ui/icons"
)

// The one-window layout's documented widths: a server rail of 56–64 DIP, a
// sidebar of 240–340, and a right context panel of 280–560. The shell picks
// one value inside each band.
const (
	railWidth       = 60
	sidebarWidth    = 280
	rightPanelWidth = 340
	terminalHeight  = 240
)

// view is the whole main window: the server rail, the sidebar, the session
// content with the transcript, pending chip, composer, and terminal drawer,
// and the right context panel. The app's own theme carries its accent on
// the current appearance and follows the desktop's preferences.
func (d *Desktop) view(c *ui.Context) {
	d.viewMu.Lock()
	defer d.viewMu.Unlock()
	c.SetTheme(d.themeFor(c))
	d.syncSessionView()
	d.syncSheet()
	d.syncPanel()
	d.syncDrawer()
	t := c.Theme()
	ui.Row(c).Fill().Background(t.Background).Children(func() {
		d.rail(c)
		d.sidebar(c)
		ui.Column(c).Grow(1).FillHeight().Children(func() {
			d.header(c)
			ui.Row(c).Grow(1).Children(func() {
				ui.Column(c).Grow(1).FillHeight().Children(func() {
					if _, _, ok := d.activeSession(); !ok {
						d.sessionEmptyState(c)
					} else {
						if d.staleSession() {
							d.staleNotice(c)
						} else {
							d.transcript.view(c)
						}
						d.sheetNoticeView(c)
						d.pendingChip(c)
						d.composerView(c)
						if d.terminalOpen {
							d.terminalDrawer(c)
						}
					}
				})
				if d.rightOpen {
					if _, _, ok := d.activeSession(); ok {
						d.rightPanel(c)
					}
				}
			})
		})
	})
	d.sheetOverlay(c)
}

// syncSessionView mirrors the open session's projection into the
// transcript. The core's revision advances with every projection mutation —
// a fresh sync read, a durable event, a streaming delta, an optimistic
// prompt echo — so the rows rebuild whenever any of those landed, and the
// keyed list keeps its place. A session change starts a fresh transcript;
// a revision bump on the open session replaces the live window and keeps
// the pages the user loaded earlier in front of it.
func (d *Desktop) syncSessionView() {
	d.mu.Lock()
	sessionID := d.activeSessionID
	d.mu.Unlock()
	if sessionID == "" {
		if d.shownSession != "" {
			d.transcript = newTranscript()
			d.paging = transcriptPaging{}
			d.shownSession = ""
			d.shownRevision = 0
		}
		return
	}
	revision := d.core.Revision()
	if sessionID == d.shownSession && revision == d.shownRevision {
		return
	}
	fresh := sessionID != d.shownSession
	_, proj, ok := d.activeSession()
	if fresh {
		// A session change carries nothing over — even before the new
		// session's projection has synced.
		d.transcript = newTranscript()
		d.paging = transcriptPaging{}
	}
	if !ok {
		// The projection has not synced yet: the empty state shows until
		// the sync read lands.
		d.transcript = newTranscript()
		d.paging = transcriptPaging{}
		d.shownSession = sessionID
		d.shownRevision = revision
		return
	}
	live := d.rebuildTranscriptPaging(transcriptRows(&proj), fresh)
	d.transcript.earlier = d.loadEarlierPage
	d.transcript.SetRows(live)
	d.transcript.setMore(d.paging.pagedAt > 0)
	if fresh {
		// The slash menu's entries ride the focused session's workspace.
		d.refreshCommands(proj.Session.WorkspaceID)
	}
	d.shownSession = sessionID
	d.shownRevision = revision
}

// transcriptPageRows is how many rows of the open session's projection the
// transcript shows before the user pages: the live window opens on the
// newest page, and load-earlier prepends the next older page. The
// projection itself bounds what the client carries — the newest messages
// within the core's documented limits — so paging walks the history the
// client holds.
const transcriptPageRows = 40

// transcriptPaging is the shell's side of the transcript's load-earlier
// paging: the full row list the open session's projection yields, the index
// the live window starts at, and the index the loaded pages reached — each
// anchored by its row's stable ID so a rebuild re-finds it. All of it lives
// on the UI thread.
type transcriptPaging struct {
	rows      []TranscriptRow
	liveAt    int
	pagedAt   int
	liveFrom  string
	pagedFrom string
}

// rebuildTranscriptPaging lays the open session's projection out for the
// transcript and returns the live rows: everything from the live anchor to
// the newest turn, with the pages loaded earlier in front of it. A fresh
// transcript opens the newest page; a rebuild re-anchors the paging on the
// row IDs it kept, walks down to the oldest loaded row the projection still
// holds when a front trim removed the anchor, and restarts from the newest
// page when a history rewrite took the live anchor away.
func (d *Desktop) rebuildTranscriptPaging(rows []TranscriptRow, fresh bool) []TranscriptRow {
	p := &d.paging
	p.rows = rows
	open := func() []TranscriptRow {
		p.liveAt = max(0, len(rows)-transcriptPageRows)
		p.pagedAt = p.liveAt
		p.liveFrom = rowIDAt(rows, p.liveAt)
		p.pagedFrom = p.liveFrom
		return rows[p.liveAt:]
	}
	if fresh || len(rows) == 0 {
		return open()
	}
	p.liveAt = indexOfRowID(rows, p.liveFrom)
	if p.liveAt < 0 {
		// The row the live window anchored on is gone — a committed revert
		// rewrote the history the user was paging. The stale pages go with
		// it: a fresh transcript opens the newest page again.
		d.transcript = newTranscript()
		return open()
	}
	p.pagedAt = indexOfRowID(rows, p.pagedFrom)
	if p.pagedAt < 0 {
		// The oldest loaded row is gone — the client bound trimmed the
		// front. Walk down to the oldest loaded row the projection still
		// holds; the dropped rows stay visible in their loaded pages.
		p.pagedAt = p.liveAt
		for i := p.liveAt - 1; i >= 0; i-- {
			if !loadedHasRow(d.transcript, rows[i].ID) {
				break
			}
			p.pagedAt = i
		}
	}
	p.liveFrom = rows[p.liveAt].ID
	p.pagedFrom = rows[p.pagedAt].ID
	return rows[p.liveAt:]
}

// loadEarlierPage is the transcript's earlier source: the next page of rows
// the open session's projection holds above the loaded pages, and whether
// still older rows remain after it. It runs on the UI thread.
func (d *Desktop) loadEarlierPage() ([]TranscriptRow, bool) {
	p := &d.paging
	start := max(0, p.pagedAt-transcriptPageRows)
	page := p.rows[start:p.pagedAt]
	p.pagedAt = start
	p.pagedFrom = rowIDAt(p.rows, start)
	return page, p.pagedAt > 0
}

// loadedHasRow reports whether the transcript's loaded pages carry a row ID.
func loadedHasRow(tr *transcript, id string) bool {
	for _, row := range tr.loaded {
		if row.ID == id {
			return true
		}
	}
	return false
}

// indexOfRowID finds a row's index by its stable ID, -1 when absent.
func indexOfRowID(rows []TranscriptRow, id string) int {
	for i, row := range rows {
		if row.ID == id {
			return i
		}
	}
	return -1
}

// rowIDAt is the row ID at an index, empty when the index is out of range.
func rowIDAt(rows []TranscriptRow, i int) string {
	if i >= 0 && i < len(rows) {
		return rows[i].ID
	}
	return ""
}

// staleSession reports whether the open session's projection is stale: the
// core stopped interpreting its durable events, so the projection's content
// is no longer trustworthy and the shell must say so instead of rendering it.
func (d *Desktop) staleSession() bool {
	_, proj, ok := d.activeSession()
	return ok && proj.Stale
}

// staleNotice is what the shell shows in place of a stale projection's
// transcript, and why: the projection's content is withheld until a fresh
// sync read replaces it.
func (d *Desktop) staleNotice(c *ui.Context) {
	t := c.Theme()
	ui.Row(c.Key("stale-notice")).Grow(1).FillWidth().Justify(ui.Center).AlignItems(ui.Center).
		Padding(16, 12).Role(ui.RoleAlert).Label(msg(c, "shell.stale.title", nil)).
		Children(func() {
			ui.Column(c).MaxWidth(560).Gap(8).Children(func() {
				ui.Text(c, msg(c, "shell.stale.title", nil)).TextColor(t.Danger).Bold()
				ui.Text(c, msg(c, "shell.stale.body", nil)).
					TextColor(t.TextMuted)
			})
		})
}

// rail is the server rail: one entry per attached server with a state dot,
// and the settings gear at the bottom.
func (d *Desktop) rail(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("rail")).Width(railWidth).FillHeight().Gap(10).Padding(10, 8).
		AlignItems(ui.Center).
		Label(msg(c, "shell.rail.label", nil)).
		BorderWidth(0, 1, 0, 0).BorderColor(t.Border).
		Children(func() {
			for _, serverID := range d.core.Servers() {
				serverID := serverID
				active := d.activeServerIs(serverID)
				state, err := d.serverState(serverID)
				if err != nil {
					continue
				}
				ui.Column(c.Key("rail-" + serverID)).Gap(2).AlignItems(ui.Center).Children(func() {
					button := ui.Button(c, "").Label(msg(c, "shell.rail.server",
						map[string]any{"name": d.serverDisplayName(serverID)})).
						Children(func() { ui.Icon(c, icons.Server) })
					if active {
						button.Background(t.Accent)
					}
					if button.Clicked() {
						d.selectServer(serverID)
					}
					ui.Box(c).Width(8).Height(8).Radius(4).
						Background(stateDotColor(t, state))
				})
			}
			ui.Spacer(c)
			if ui.Button(c, "").Label(msg(c, "shell.rail.settings", nil)).Children(func() {
				ui.Icon(c, icons.Settings)
			}).Clicked() {
				d.openSettings()
			}
		})
}

// serverDisplayName is a rail entry's label: a name the shell recorded, or
// the registry's, or a short identity.
func (d *Desktop) serverDisplayName(serverID string) string {
	d.mu.Lock()
	name := d.serverNames[serverID]
	d.mu.Unlock()
	if name != "" {
		return name
	}
	if entry, ok := d.registry.Get(serverID); ok && entry.Name != "" {
		return entry.Name
	}
	return shortID(serverID)
}

// setServerName records an attached server's display name.
func (d *Desktop) setServerName(serverID, name string) {
	d.mu.Lock()
	if d.serverNames == nil {
		d.serverNames = map[string]string{}
	}
	d.serverNames[serverID] = name
	d.mu.Unlock()
}

// serverState copies one attached server's connection state name.
func (d *Desktop) serverState(serverID string) (clientkit.State, error) {
	server, err := d.core.Server(serverID)
	if err != nil {
		return "", err
	}
	return server.State(), nil
}

// activeServerIs reports whether the rail entry is the active server.
func (d *Desktop) activeServerIs(serverID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.activeServerID == serverID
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

// sidebar is the workspace groups with their sessions, filtered by the
// search field, with status badges and nested children.
func (d *Desktop) sidebar(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("sidebar")).Width(sidebarWidth).FillHeight().Padding(12, 12).Gap(8).
		Label(msg(c, "shell.sidebar.label", nil)).
		BorderWidth(0, 1, 0, 0).BorderColor(t.Border).
		Children(func() {
			server, _, ok := d.activeServer()
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Artemis").Bold()
				ui.Spacer(c)
			})
			if ui.Button(c.Key("add-workspace"), msg(c, "shell.addProject", nil)).Justify(ui.Start).Clicked() {
				d.quickAddWorkspace()
			}
			ui.TextInput(c.Key("session-filter"), &d.filter).Placeholder(msg(c, "shell.searchSessions", nil)).
				Label(msg(c, "shell.filterSessions", nil))
			ui.Column(c).Grow(1).Gap(10).Children(func() {
				if !ok {
					ui.Text(c, msg(c, "shell.noServer", nil)).TextColor(t.TextMuted)
					return
				}
				// Workspace groups in the server's order; each group lists
				// its sessions, children nested under their parent.
				workspaces := server.Workspaces()
				if len(workspaces) == 0 {
					ui.Column(c).Gap(4).Padding(10, 0).Children(func() {
						ui.Text(c, msg(c, "shell.noProjects", nil)).Bold()
						ui.Text(c, msg(c, "shell.noProjects.hint", nil)).TextColor(t.TextMuted).FontSize(12)
					})
				}
				rows := make([]groupSession, 0, len(server.Summaries()))
				for _, summary := range server.Summaries() {
					parent := ""
					if v, ok := summary.ParentID.Get(); ok {
						parent = string(v)
					}
					depth := 0
					if v, ok := summary.Depth.Get(); ok {
						depth = int(v)
					}
					rows = append(rows, groupSession{
						ID:        string(summary.ID),
						Title:     summary.Title,
						Status:    string(summary.Status),
						Workspace: string(summary.WorkspaceID),
						Parent:    parent,
						Depth:     depth,
						Updated:   summary.Updated,
					})
				}
				for _, workspace := range workspaces {
					workspace := workspace
					members := workspaceSessions(rows, string(workspace.ID))
					if !d.groupVisible(workspace.Name, members) {
						continue
					}
					ui.Column(c.Key("ws-" + string(workspace.ID))).Gap(4).Children(func() {
						ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Text(c, workspace.Name).Bold().FontSize(12)
							ui.Spacer(c)
							if ui.Button(c, msg(c, "shell.newSession", nil)).Label(msg(c, "shell.newSessionIn",
								map[string]any{"workspace": workspace.Name})).Clicked() {
								d.createSession(string(workspace.ID))
							}
						})
						d.sessionTree(c, members, rootSessions(members), 0)
					})
				}
			})
		})
}

// workspaceSessions collects one workspace's sessions, in the order the
// server's list delivered them.
func workspaceSessions(rows []groupSession, workspace string) []groupSession {
	var out []groupSession
	for _, session := range rows {
		if session.Workspace == workspace {
			out = append(out, session)
		}
	}
	return out
}

// rootSessions sorts a workspace's parent sessions, newest first. The
// children hang off them in the tree; they are not members.
func rootSessions(members []groupSession) []groupSession {
	var roots []groupSession
	for _, session := range members {
		if session.Parent == "" {
			roots = append(roots, session)
		}
	}
	// Newest first.
	for i := 1; i < len(roots); i++ {
		for j := i; j > 0 && newerSession(roots[j], roots[j-1]); j-- {
			roots[j], roots[j-1] = roots[j-1], roots[j]
		}
	}
	return roots
}

// groupSession is one sidebar row's summary, in the shell's own shape.
type groupSession struct {
	ID        string
	Title     string
	Status    string
	Workspace string
	Parent    string
	Depth     int
	Updated   int64
}

// newerSession reports whether a sorts after b: the newer update wins, an
// active session over an idle one.
func newerSession(a, b groupSession) bool {
	if a.Updated != b.Updated {
		return a.Updated > b.Updated
	}
	return a.ID > b.ID
}

// groupVisible reports whether the group's name or any member matches the
// filter.
func (d *Desktop) groupVisible(name string, members []groupSession) bool {
	needle := strings.ToLower(d.filter)
	if needle == "" {
		return true
	}
	if strings.Contains(strings.ToLower(name), needle) {
		return true
	}
	for _, session := range members {
		if strings.Contains(strings.ToLower(session.Title), needle) {
			return true
		}
	}
	return false
}

// sessionTree builds one group's session rows: the roots first, each
// root's children nested after it, each child's own children after it. A
// session renders exactly once: the tree walks the parent links.
func (d *Desktop) sessionTree(c *ui.Context, members, sessions []groupSession, depth int) {
	for _, session := range sessions {
		d.sessionRow(c, session, depth)
		d.sessionTree(c, members, childrenOf(members, session.ID), depth+1)
	}
}

// sessionRow builds one session row; depth indents the children.
func (d *Desktop) sessionRow(c *ui.Context, session groupSession, depth int) {
	t := c.Theme()
	d.mu.Lock()
	selected := d.activeSessionID
	d.mu.Unlock()
	label := session.Title
	if label == "" {
		label = msg(c, "shell.untitled", nil)
	}
	for n := 0; n < depth; n++ {
		label = "  ↳ " + label
	}
	ui.Column(c.Key("ses-" + session.ID)).Gap(0).Children(func() {
		button := ui.Button(c, label).Justify(ui.Start).Height(28).Grow(1)
		if session.ID == selected {
			button.Background(t.SurfacePressed)
		}
		if button.Clicked() {
			d.selectSession(session.ID)
		}
			statusText := sessionStatusText(c, session.Status)
			ui.Row(c).Gap(4).AlignItems(ui.Center).Role(ui.RoleStatus).Label(statusText).Children(func() {
				ui.Box(c).Width(6).Height(6).Radius(3).
					Background(sessionDotColor(t, session.Status))
				if session.Status != "idle" {
					ui.Text(c, statusText).TextColor(t.TextMuted).FontSize(11)
				}
			})
	})
}

// childrenOf collects the sessions nested directly under a parent.
func childrenOf(members []groupSession, parent string) []groupSession {
	var out []groupSession
	for _, session := range members {
		if session.Parent == parent {
			out = append(out, session)
		}
	}
	return out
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

// sessionTitle is a session's display title, or the untitled placeholder in
// the user's language.
func sessionTitle(c *ui.Context, title string) string {
	if trimmed := strings.TrimSpace(title); trimmed != "" {
		return trimmed
	}
	return msg(c, "shell.untitled", nil)
}

// sessionStatusText is a session's status in the user's words. The row
// shows it only when it is not idle: a dot carries the resting state, and a
// line that says "idle" on every row is noise.
func sessionStatusText(c *ui.Context, status string) string {
	switch status {
	case "busy":
		return msg(c, "shell.status.running", nil)
	case "idle":
		return msg(c, "shell.status.idle", nil)
	}
	return status
}

func (d *Desktop) sessionEmptyState(c *ui.Context) {
	t := c.Theme()
	d.mu.Lock()
	opening := d.activeSessionID != ""
	d.mu.Unlock()
	ui.Column(c).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Padding(24, 24).Children(func() {
		ui.Column(c).MaxWidth(560).Gap(12).AlignItems(ui.Center).Children(func() {
			if opening {
				ui.Text(c, msg(c, "shell.opening", nil)).Bold().FontSize(20)
				ui.Text(c, msg(c, "shell.opening.hint", nil)).TextColor(t.TextMuted)
				return
			}
			server, _, ok := d.activeServer()
			if !ok {
				ui.Text(c, msg(c, "shell.connect", nil)).Bold().FontSize(20)
				ui.Text(c, msg(c, "shell.connect.hint", nil)).TextColor(t.TextMuted)
				if ui.PrimaryButton(c, msg(c, "shell.addServer", nil)).Clicked() {
					d.mu.Lock()
					d.settingsNav = 2
					d.mu.Unlock()
					d.openSettings()
				}
				return
			}
			workspaces := server.Workspaces()
			if len(workspaces) == 0 {
				ui.Text(c, msg(c, "shell.chooseWhere", nil)).Bold().FontSize(20)
				ui.Text(c, msg(c, "shell.chooseWhere.hint", nil)).
					TextColor(t.TextMuted).Justify(ui.Center)
				if ui.PrimaryButton(c, msg(c, "shell.addProject", nil)).Clicked() {
					d.quickAddWorkspace()
				}
				return
			}
			ui.Text(c, msg(c, "shell.startSession", nil)).Bold().FontSize(20)
			ui.Text(c, msg(c, "shell.startSession.hint", nil)).
				TextColor(t.TextMuted)
			for _, workspace := range workspaces {
				workspace := workspace
				if ui.Button(c.Key("empty-new-session-"+string(workspace.ID)), msg(c, "shell.newSessionIn",
					map[string]any{"workspace": workspace.Name})).
					Justify(ui.Start).Clicked() {
					d.createSession(string(workspace.ID))
				}
			}
		})
	})
}

// header is the content header: workspace and session context, live state,
// review, terminal, and context-panel actions.
func (d *Desktop) header(c *ui.Context) {
	t := c.Theme()
	server, proj, open := d.activeSession()
	title := msg(c, "shell.header.fallback", nil)
	workspace := ""
	status := ""
	if open {
		title = sessionTitle(c, proj.Session.Title)
		for _, item := range server.Workspaces() {
			if item.ID == proj.Session.WorkspaceID {
				workspace = item.Name
				break
			}
		}
		status = msg(c, "shell.status.idle", nil)
		if proj.Execution != nil && string(proj.Execution.Status) == "running" {
			status = msg(c, "shell.status.running", nil)
		}
	}
	ui.Row(c.Key("header")).Height(56).Padding(0, 18).Gap(10).AlignItems(ui.Center).
		BorderWidth(0, 0, 1, 0).BorderColor(t.Border).
		Children(func() {
			ui.Column(c).Gap(1).Children(func() {
				ui.Text(c, title).Bold()
				if workspace != "" {
					ui.Text(c, workspace).TextColor(t.TextMuted).FontSize(11)
				}
			})
			if status != "" {
				ui.Row(c).Gap(5).AlignItems(ui.Center).Padding(3, 8).Background(t.Surface).Radius(9).
					Role(ui.RoleStatus).Label(msg(c, "shell.sessionStatus",
						map[string]any{"status": status})).Children(func() {
					ui.Box(c).Width(6).Height(6).Radius(3).Background(sessionDotColor(t, string(proj.Session.Status)))
					ui.Text(c, status).FontSize(11).TextColor(t.TextMuted)
				})
			}
			ui.Spacer(c)
			if open {
				if ui.Button(c.Key("review-changes"), msg(c, "shell.reviewChanges", nil)).Clicked() {
					d.rightOpen = true
					d.rightTab = 1
				}
				if ui.Button(c.Key("terminal-toggle"), msg(c, "shell.terminal", nil)).
					Label(msg(c, "shell.toggleTerminal", nil)).Clicked() {
					d.terminalOpen = !d.terminalOpen
				}
				if ui.Button(c, "").Label(msg(c, "shell.togglePanel", nil)).Children(func() {
					ui.Icon(c, icons.PanelRight)
				}).Clicked() {
					d.rightOpen = !d.rightOpen
				}
			}
		})
}

// sheetNoticeView is the transient notice a watched resolution or a lost
// race leaves: the sheet that was showing the ask says who handled it, and
// the user dismisses the notice.
func (d *Desktop) sheetNoticeView(c *ui.Context) {
	d.mu.Lock()
	notice := d.sheetNotice
	d.mu.Unlock()
	if notice == "" {
		return
	}
	t := c.Theme()
	ui.Row(c.Key("sheet-notice")).Gap(6).AlignItems(ui.Center).Justify(ui.Center).
		Padding(4, 0).Children(func() {
		pill := ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(4, 10).
			Background(t.Surface).Radius(10).
			Role(ui.RoleStatus).Label(notice)
		pill.Children(func() {
			ui.Icon(c, icons.Bell).FontSize(14)
			ui.Text(c, notice).FontSize(12)
				if ui.Button(c, "").Label(msg(c, "shell.dismissNotice", nil)).Children(func() {
				ui.Icon(c, icons.Close).FontSize(12)
			}).Clicked() {
				d.mu.Lock()
				d.sheetNotice = ""
				d.mu.Unlock()
			}
		})
	})
}

// pendingChip shows the pending asks while anything is pending: approvals
// and questions, the same counts the sidebar badge and the tray mirror.
func (d *Desktop) pendingChip(c *ui.Context) {
	_, proj, ok := d.activeSession()
	if !ok {
		return
	}
	approvals, questions := PendingCount(&proj)
	if approvals == 0 && questions == 0 {
		return
	}
	t := c.Theme()
	var text string
	switch {
	case approvals > 0 && questions > 0:
		text = msg(c, "shell.pending.approvals", map[string]any{"count": approvals}) +
			" · " + msg(c, "shell.pending.questions", map[string]any{"count": questions})
	case approvals > 0:
		text = msg(c, "shell.pending.approvalSuffix", map[string]any{"count": approvals})
	default:
		text = msg(c, "shell.pending.questionSuffix", map[string]any{"count": questions})
	}
	ui.Row(c.Key("pending-chip")).Gap(6).AlignItems(ui.Center).Justify(ui.Center).
		Padding(4, 0).Children(func() {
		pill := ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(4, 10).
			Background(t.SurfacePressed).Radius(10).
			Role(ui.RoleStatus).Label(text)
		pill.Children(func() {
			ui.Icon(c, icons.Bell).FontSize(14).TextColor(t.Warning)
			ui.Text(c, text).FontSize(12)
		})
	})
}

// itoa is the small positive-integer formatter the shell uses.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// composerView shows the composer with the open session's live state.
func (d *Desktop) composerView(c *ui.Context) {
	if _, proj, ok := d.activeSession(); ok {
		d.composer.running = proj.Execution != nil &&
			string(proj.Execution.Status) == "running"
	} else {
		// Nothing open: the composer still renders, sends to nothing.
		d.composer.running = false
	}
	d.composer.view(c)
}

// rightPanel is the read-only context panel: Files, Changes, and the todo
// projection.
func (d *Desktop) rightPanel(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("right-panel")).Width(rightPanelWidth).FillHeight().Padding(10, 12).Gap(8).
		Label(msg(c, "shell.contextPanel", nil)).
		BorderWidth(0, 0, 0, 1).BorderColor(t.Border).
		Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Tabs(c, &d.rightTab, msg(c, "shell.tab.files", nil),
					msg(c, "shell.tab.changes", nil), msg(c, "shell.tab.todos", nil))
				ui.Spacer(c)
				if ui.Button(c, "").Label(msg(c, "shell.closePanel", nil)).Children(func() {
					ui.Icon(c, icons.Close)
				}).Clicked() {
					d.rightOpen = false
				}
			})
			switch d.rightTab {
			case 0:
				d.filesView(c)
			case 1:
				d.changesView(c)
			case 2:
				d.todoList(c)
			}
		})
}

// todoList renders the open session's todo projection.
func (d *Desktop) todoList(c *ui.Context) {
	t := c.Theme()
	_, proj, ok := d.activeSession()
	if !ok || len(proj.Todos) == 0 {
		ui.Text(c, msg(c, "shell.noTodos", nil)).TextColor(t.TextMuted)
		return
	}
	for _, todo := range proj.Todos {
		todo := todo
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Width(8).Height(8).Radius(4).
				Background(todoStatusColor(t, string(todo.Status)))
			ui.Text(c, todo.Content).Grow(1)
			ui.Text(c, todoStatusText(c, string(todo.Status))).TextColor(t.TextMuted).FontSize(11)
		})
	}
}

// todoStatusText is a todo's status in the user's words.
func todoStatusText(c *ui.Context, status string) string {
	switch status {
	case "in-progress":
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

// selectServer makes a rail entry the active server.
func (d *Desktop) selectServer(serverID string) {
	d.mu.Lock()
	d.activeServerID = serverID
	d.mu.Unlock()
	d.composer.Reset()
	d.transcript = newTranscript()
	d.clearSheet()
	d.clearPanel()
	d.clearTerminals()
	d.saveNavigation()
}
