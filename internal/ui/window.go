package ui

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

// The one-window layout's documented widths: a sidebar of 240–340 and a
// side pane at 45% of the body with a 240-DIP floor. The shell picks one
// value inside each band.
const (
	sidebarWidth = 264
	// sidebarBorderWidth is the hairline between the sidebar and the
	// content; the outer sidebar box includes it.
	sidebarBorderWidth = 1
	// headerHeight is the content header's band, which the macOS traffic
	// lights center on when the system title bar is hidden: the reference
	// WorkspaceHeader's 48 DIPs.
	headerHeight = 48
	// headerInset is the header's horizontal padding, the reference header's
	// p-2 (8 DIPs).
	headerInset = 8
	// headerActionSize and headerActionGap are the trailing icon group's
	// target and spacing: the reference header's 28 DIP icon-md buttons with
	// its 2 DIP gap.
	headerActionSize = 28
	headerActionGap  = 2
	// sidebarToggleSize is the sidebar action's hit box, the shared quiet
	// action's 28 DIPs, centered on the header band.
	sidebarToggleSize = 28
	// sidebarAnimation is the sidebar's collapse and expand motion: DESIGN's
	// 150–200 ms band, ease-out.
	sidebarAnimation = 180 * time.Millisecond
	// sessionOpenTimeout is how long a selected session's first projection
	// may fail or stay unsynced before the opening placeholder switches to
	// an explicit retry view. The background sync keeps running either way.
	sessionOpenTimeout = 20 * time.Second
	// confirmDialogWidth is the width of the sidebar's delete confirmation:
	// wide enough to name the object, narrow enough to stay a dialog.
	confirmDialogWidth = 420
	// serverMenuWidth is the server switcher popover's width, the
	// reference's remote-server menu (RemoteProjectMenu.tsx:58, w-64).
	serverMenuWidth float32 = 256
	// serverMenuRowHeight is a server menu row's minimum height, the
	// reference's dropdown item (dropdown-menu.tsx:96, min-h-7).
	serverMenuRowHeight float32 = 28
)

// view is the whole main window: the sidebar, the session content with the
// transcript, pending chip, composer, and terminal panel, and the side
// pane beside it all at the content column's full height.
func (d *Desktop) view(c *ui.Context) {
	d.viewMu.Lock()
	defer d.viewMu.Unlock()
	c.SetTheme(d.themeFor(c))
	// A session-less workspace is a draft: the landing opens one before the
	// build so the first frame already shows the greeting and composer.
	d.ensureDraft()
	d.syncSessionView()
	d.syncRestart()
	d.syncModels()
	d.syncSheet()
	d.syncPane()
	if server, _, ok := d.activeServer(); ok {
		d.pruneSubagentPaneTabs(server)
	}
	d.syncPanel()
	d.syncTerminals()
	d.mu.Lock()
	settingsOpen := d.settingsOpen
	automationsOpen := d.automationsOpen
	d.mu.Unlock()
	if settingsOpen {
		// The Settings page is the shell's second level: it replaces the
		// whole window the way the reference's settings tab does, and its
		// back row is the way out. The session's overlays stay behind it —
		// a waiting ask is still queued and the notifications still fire.
		d.settingsPage(c)
		// A pairing link can arrive while Settings owns the window: its
		// confirmation sits above Settings, not behind it.
		d.pairConfirmDialog(c)
		d.updatePromptDialog(c)
		return
	}
	t := c.Theme()
	d.mu.Lock()
	sidebarOpen := d.sidebarOpen
	d.mu.Unlock()
	sidebarTarget := float32(0)
	if sidebarOpen {
		sidebarTarget = sidebarWidth
	}
	shell := ui.Row(c.Key("shell")).Fill().Background(t.Background)
	sidebarNow := shell.Animate("sidebar-width", sidebarTarget, sidebarAnimation)
	// The pane's animated share of the body: its saved percentage while
	// open, zero while closed.
	paneFraction := shell.Animate("pane-width", d.paneFractionTarget(), paneAnimation)
	shell.Children(func() {
		// A hidden title bar leaves the traffic lights over the window's
		// top-left corner, where no flow child can hold the sidebar action
		// without moving with the content: it floats there on its own. It
		// is built first so Tab reaches it before the content, and painted
		// over the flow by its z-index.
		if c.TitleBar().Height > 0 || d.draftWorkspace != "" || automationsOpen {
			// The draft page has no header band, so its sidebar action is
			// always the floating one; the session pages keep it in the
			// header when the platform has no title bar band for it.
			d.sidebarToggle(c)
		}
		if sidebarNow > 0 {
			d.sidebar(c, sidebarNow)
		}
		if automationsOpen {
			d.automationsPageContent(c, sidebarNow)
			return
		}
		content := func() {
			ui.Column(c).Grow(1).FillHeight().Children(func() {
				if d.draftWorkspace == "" {
					// The draft page floats its actions over the page instead,
					// as the reference layout does: no title band, no hairline.
					d.header(c, sidebarNow)
				}
				ui.Row(c).Grow(1).Children(func() {
					column := ui.Column(c.Key("content-column")).Grow(1).FillHeight()
					d.terminalColumnH = column.Bounds().H
					d.contentWidth = column.Bounds().W
					d.terminalFraction = column.Animate("terminal-fraction",
						d.terminalFractionTarget(), terminalAnimation)
					column.Children(func() {
						if _, _, ok := d.activeSession(); !ok {
							if d.draftWorkspace != "" {
								d.draftBody(c)
							} else {
								d.sessionEmptyState(c)
							}
						} else {
							content := func() {
								if d.staleSession() {
									d.staleNotice(c)
								} else {
									d.transcript.onOpenFile = d.openTranscriptFilePreview
									d.transcript.view(c, d.contentWidth, d.copyTranscript, d.openTranscriptAttachment)
								}
								d.sheetNoticeView(c)
								// The ask dock takes the composer's slot while
								// the shown ask waits, so the pending chip —
								// whose count the dock itself is — and the
								// composer hold back until it is answered. The
								// chip stays up when more asks queue behind:
								// the dock cannot count what it does not show.
								ask := d.approvalDockView(c)
								ask = d.questionDockView(c) || ask
								_, proj, ok := d.activeSession()
								queued := ok && len(pendingAsks(&proj)) > 1
								if !ask || queued {
									d.pendingChip(c)
								}
								d.failureBanner(c)
								if !ask {
									if _, proj, ok := d.activeSession(); ok && !proj.Session.DirectoryAvailable.Or(true) {
										clientui.WorktreeReadOnlyBanner(c)
									} else {
										d.composerView(c)
									}
								}
							}
							if d.terminalVisible() {
								d.splitTerminal(c, content)
							} else {
								content()
							}
						}
					})
				})
			})
		}
		d.splitPane(c, paneFraction, content)
	})
	d.workspaceDialogView(c)
	d.deleteDialogsView(c)
	d.jobOutputDialogView(c)
	d.attachmentViewerView(c)
	d.pairConfirmDialog(c)
	d.sshProviderSyncDialog(c)
	d.updatePromptDialog(c)
	if automationsOpen {
		clientui.AutomationsDialogs(c, d.automationController())
	}
}

// syncSessionView mirrors the open session's projection into the
// transcript. The core's revision advances with every projection mutation —
// a fresh sync read, a durable event, a streaming delta, an optimistic
// syncRestart records each attached server's restart mark, clears the
// volatile flags a restart killed — an in-flight compaction request dies
// with the process — and toasts the notice once for the server the user is
// working on. A background server's restart updates its mark silently.
func (d *Desktop) syncRestart() {
	_, activeID, _ := d.activeServer()
	type mark struct {
		id string
		at int64
	}
	var fresh []mark
	for _, id := range d.core.Servers() {
		server, err := d.core.Server(id)
		if err != nil {
			continue
		}
		if at := server.RestartedAt(); at != 0 {
			fresh = append(fresh, mark{id, at})
		}
	}
	if len(fresh) == 0 {
		return
	}
	notice := ""
	d.mu.Lock()
	if d.restartSeen == nil {
		d.restartSeen = map[string]int64{}
	}
	for _, item := range fresh {
		if d.restartSeen[item.id] == item.at {
			continue
		}
		d.restartSeen[item.id] = item.at
		d.compacting = nil
		if item.id == activeID {
			notice = "shell.serverRestarted"
		}
	}
	d.mu.Unlock()
	if notice != "" && d.composer.notice == "" {
		d.composer.notice = notice
	}
}

// prompt echo — so the rows rebuild whenever any of those landed, and the
// keyed list keeps its place. A session change starts a fresh transcript;
// a revision bump on the open session replaces the live window and keeps
// the pages the user loaded earlier in front of it.
func (d *Desktop) syncSessionView() {
	d.mu.Lock()
	sessionID := d.activeSessionID
	d.mu.Unlock()
	d.trackSessionOpenWait(sessionID)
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
	server, proj, ok := d.activeSession()
	if fresh {
		// A session change carries nothing over — even before the new
		// session's projection has synced.
		d.transcript = newTranscript()
		d.paging = transcriptPaging{}
		d.shownWorkspace = ""
		d.shownSummarySeen = false
	}
	summaryListed := false
	if server != nil {
		for _, summary := range server.Summaries() {
			if string(summary.ID) == sessionID {
				summaryListed = true
				break
			}
		}
	}
	// Once this open session has appeared in the sidebar's summary list,
	// its later removal is an external delete: open its workspace's draft
	// rather than staying on a deleted session (whose projection a sync
	// read can also briefly recreate empty).
	if !fresh && d.shownSummarySeen && !summaryListed {
		workspace := d.shownWorkspace
		d.shownWorkspace = ""
		d.shownSummarySeen = false
		if server != nil {
			workspaceAlive := false
			for _, ws := range server.Workspaces() {
				if string(ws.ID) == workspace {
					workspaceAlive = true
					break
				}
			}
			if workspaceAlive {
				d.startDraft(workspace)
				return
			}
		}
		// The workspace itself is gone too: persist the cleared session
		// before any fallback draft lands, then open a live workspace's
		// draft (or leave the empty draft state) as a local delete does.
		d.mu.Lock()
		d.activeSessionID = ""
		if d.draftWorkspace == workspace {
			d.draftWorkspace = ""
		}
		d.mu.Unlock()
		d.saveNavigation()
		d.ensureDraft()
		return
	}
	if !ok {
		if server != nil && server.SessionSyncError(clientcore.ParseID(sessionID)) != nil {
			d.mu.Lock()
			fromRestore := d.restoredSessionID == sessionID
			d.mu.Unlock()
			if fromRestore {
				// A restored session whose initial sync ended without a
				// projection (gone or refused) leaves the dead selection now
				// instead of holding the opening placeholder forever. A
				// manual selection stays put with the error and retry view.
				d.fallbackFromFailedOpen(server, sessionID)
				return
			}
		}
		// The projection has not synced yet: the empty state shows until
		// the sync read lands.
		d.transcript = newTranscript()
		d.paging = transcriptPaging{}
		d.shownSession = sessionID
		d.shownRevision = revision
		return
	}
	if d.sessionOpenTimer != nil {
		d.sessionOpenTimer.Stop()
		d.sessionOpenTimer = nil
	}
	d.sessionOpenSince = time.Time{}
	d.shownWorkspace = string(proj.Session.WorkspaceID)
	if summaryListed {
		d.shownSummarySeen = true
	}
	live := d.rebuildTranscriptPaging(clientui.BuildTranscript(&proj), fresh)
	d.transcript.earlier = d.loadEarlierPage
	d.transcript.syncHistoryFolding(live)
	d.transcript.copied = func(id string) bool { return d.transcriptCopied[id] }
	d.transcript.SetEntries(live)
	d.transcript.setMore(d.paging.pagedAt > 0)
	if fresh {
		// The slash panel's sections ride the focused session's workspace.
		d.refreshCommands(proj.Session.WorkspaceID)
		d.refreshSkills(proj.Session.WorkspaceID)
	}
	d.shownSession = sessionID
	d.shownRevision = revision
}

// trackSessionOpenWait starts the first-open clock and its one-shot repaint
// timer when the selected session changes; it runs on the UI thread from
// syncSessionView. An empty sessionID or a loaded projection stops the timer.
func (d *Desktop) trackSessionOpenWait(sessionID string) {
	if sessionID == d.sessionOpenFor {
		return
	}
	if d.sessionOpenTimer != nil {
		d.sessionOpenTimer.Stop()
		d.sessionOpenTimer = nil
	}
	d.sessionOpenFor = sessionID
	d.sessionOpenSince = time.Time{}
	if sessionID != "" {
		d.restartSessionOpenTimer()
	}
}

// restartSessionOpenTimer re-arms the timeout clock and its repaint nudge
// after a manual retry, so the next window also lands on the retry view even
// while the session watcher retries silently in the background.
func (d *Desktop) restartSessionOpenTimer() {
	if d.sessionOpenTimer != nil {
		d.sessionOpenTimer.Stop()
	}
	d.sessionOpenSince = time.Now()
	d.sessionOpenTimer = time.AfterFunc(sessionOpenTimeout, func() {
		d.mu.Lock()
		quitting := d.quitting
		d.mu.Unlock()
		if !quitting {
			d.onMain(func() {})
		}
	})
}

// fallbackFromFailedOpen drops a session whose first sync ended in a terminal
// failure and returns to its workspace's draft (or the preferred draft), as a
// local delete does. The cleared session is persisted before the fallback
// draft saves so a relaunch never restores the dead selection.
func (d *Desktop) fallbackFromFailedOpen(server *clientcore.ServerCore, sessionID string) {
	workspace := ""
	workspaces := server.Workspaces()
	for _, summary := range server.Summaries() {
		if string(summary.ID) != sessionID {
			continue
		}
		for _, ws := range workspaces {
			if ws.ID == summary.WorkspaceID {
				workspace = string(ws.ID)
				break
			}
		}
		break
	}
	if workspace == "" && len(workspaces) > 0 {
		workspace = preferredWorkspace(server, workspaces)
	}
	d.mu.Lock()
	d.activeSessionID = ""
	d.restoredSessionID = ""
	d.mu.Unlock()
	d.shownSummarySeen = false
	d.trackSessionOpenWait("")
	if workspace != "" {
		d.startDraft(workspace)
		return
	}
	d.saveNavigation()
	d.ensureDraft()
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
	entries   []clientui.TranscriptEntry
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
func (d *Desktop) rebuildTranscriptPaging(entries []clientui.TranscriptEntry, fresh bool) []clientui.TranscriptEntry {
	p := &d.paging
	p.entries = entries
	open := func() []clientui.TranscriptEntry {
		p.liveAt = max(0, len(entries)-transcriptPageRows)
		p.pagedAt = p.liveAt
		p.liveFrom = rowIDAt(entries, p.liveAt)
		p.pagedFrom = p.liveFrom
		return entries[p.liveAt:]
	}
	if fresh || len(entries) == 0 {
		return open()
	}
	p.liveAt = indexOfRowID(entries, p.liveFrom)
	if p.liveAt < 0 {
		// The entry the live window anchored on is gone — a history rewrite
		// changed the transcript the user was paging. The stale pages go with
		// it: a fresh transcript opens the newest page again.
		d.transcript = newTranscript()
		return open()
	}
	p.pagedAt = indexOfRowID(entries, p.pagedFrom)
	if p.pagedAt < 0 {
		// The oldest loaded entry is gone — the client bound trimmed the
		// front. Walk down to the oldest loaded entry the projection still
		// holds; the dropped entries stay visible in their loaded pages.
		p.pagedAt = p.liveAt
		for i := p.liveAt - 1; i >= 0; i-- {
			if !loadedHasRow(d.transcript, entries[i].ID) {
				break
			}
			p.pagedAt = i
		}
	}
	p.liveFrom = entries[p.liveAt].ID
	p.pagedFrom = entries[p.pagedAt].ID
	return entries[p.liveAt:]
}

// loadEarlierPage is the transcript's earlier source: the next page of rows
// the open session's projection holds above the loaded pages, and whether
// still older rows remain after it. It runs on the UI thread.
func (d *Desktop) loadEarlierPage() ([]clientui.TranscriptEntry, bool) {
	p := &d.paging
	start := max(0, p.pagedAt-transcriptPageRows)
	page := p.entries[start:p.pagedAt]
	p.pagedAt = start
	p.pagedFrom = rowIDAt(p.entries, start)
	return page, p.pagedAt > 0
}

// loadedHasRow reports whether the transcript's loaded pages carry an entry
// ID.
func loadedHasRow(tr *transcript, id string) bool {
	for _, entry := range tr.loaded {
		if entry.ID == id {
			return true
		}
	}
	return false
}

// indexOfRowID finds an entry's index by its stable ID, -1 when absent.
func indexOfRowID(entries []clientui.TranscriptEntry, id string) int {
	for i, entry := range entries {
		if entry.ID == id {
			return i
		}
	}
	return -1
}

// rowIDAt is the entry ID at an index, empty when the index is out of
// range.
func rowIDAt(entries []clientui.TranscriptEntry, i int) string {
	if i >= 0 && i < len(entries) {
		return entries[i].ID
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

// sidebarFooter keeps the current server and settings at the sidebar's foot:
// the connection dot sits before the server name and the status text stays
// as one muted line under it, opening the server switcher's menu.
func (d *Desktop) sidebarFooter(c *ui.Context) {
	t := c.Theme()
	server, serverID, ok := d.activeServer()
	ui.Row(c.Key("sidebar-footer")).Gap(4).Padding(8, 8).
		BorderWidth(1, 0, 0, 0).BorderColor(t.Border).
		Children(func() {
			name := msg(c, "shell.noServer", nil)
			state := clientkit.StateDisconnected
			if ok {
				name = d.serverDisplayName(serverID)
				state = server.State()
			}
			connection := serverConnectionText(c, state)
			menu := ui.MenuBase(c.Key("server-switcher"), &d.serverMenuOpen)
			switcher := menu.Trigger
			switcher.Grow(1).Justify(ui.Start).AlignItems(ui.Center).Radius(8).Padding(4, 8).
				Label(msg(c, "shell.rail.server", map[string]any{"name": name}))
			clientui.Tooltip(c, switcher, msg(c, "sidebar.switchServer", nil))
			switch {
			case d.serverMenuOpen || switcher.Pressed():
				switcher.Background(t.SurfacePressed)
			case switcher.Hovered():
				switcher.Background(t.SurfaceHover)
			}
			switcher.Children(func() {
				// The dot is the whole button's state: the row centers it
				// against the name and the status line together.
				ui.Row(c).Gap(8).Grow(1).AlignItems(ui.Center).Children(func() {
					ui.Box(c).Width(6).Height(6).Radius(3).Background(stateDotColor(t, state))
					ui.Column(c).Gap(2).Grow(1).Children(func() {
						ui.Text(c, name).Grow(1).SingleLine()
						ui.Text(c, connection).FontSize(12).TextColor(t.TextMuted).SingleLine().
							Role(ui.RoleStatus).Label(connection)
					})
				})
			})
			d.serverMenu(c, menu)
			settings := clientui.QuietIcon(c, "sidebar-settings", msg(c, "shell.rail.settings", nil),
				msg(c, "shell.rail.settings", nil), icons.Settings)
			if settings.Clicked() {
				d.openSettings()
			}
		})
}

// serverMenu fills the server switcher's popover: the attached servers with
// their connection state, then the add action. The panel follows the
// reference's dropdown menu: the menu surface with one hairline and a soft
// shadow, 4-DIP padding, 2-DIP item gaps, 28-high rows with 8-DIP side
// padding, the menu-hover fill for the highlighted row, a 16-DIP check at
// the active row's end, and a full-bleed divider before the add action.
// designlint:allow raw-color: 黑 α 菜单阴影效果层，非调色板 token；2026-12-23 确认
func (d *Desktop) serverMenu(c *ui.Context, m ui.MenuParts) {
	t := c.Theme()
	m.Popup(func(panel ui.Element) {
		clientui.SidebarMenuPanel(t, panel)
		// The menu keeps the reference's 256-DIP width and grows with the
		// user's text scale, capped to the window like the reference's
		// viewport-bounded dropdown.
		width := serverMenuWidth * clientui.TextScale(c)
		if winW, _ := c.Size(); winW > 0 {
			if maxWidth := winW - 2*clientui.Space8; width > maxWidth {
				width = maxWidth
			}
		}
		panel.Width(width).Padding(clientui.Space4, clientui.Space0).Gap(clientui.Space2).
			Margin(clientui.Space2, 0, 0, 0).Shadow(0, 6, 20, 0, ui.RGBA(0, 0, 0, 0.18))
		item := func(row ui.Element) ui.Element {
			// The row keeps its 4-DIP side inset inside the panel: an
			// explicit FillWidth would overflow past those margins and clip
			// the highlight on the panel's right edge.
			return row.Gap(clientui.Space8).AlignItems(ui.Center).
				Padding(clientui.Space4, clientui.Space8).Radius(clientui.Space6).
				Margin(0, clientui.Space4).MinHeight(serverMenuRowHeight).
				FontSize(t.FontSize)
		}
		// highlight is the reference's menu row state: the highlighted row
		// takes the menu-hover fill, while its text stays in the foreground
		// and the active server is marked by its end check alone.
		highlight := func(row ui.Element) {
			if row.Highlighted() {
				row.Background(clientui.MenuHoverFill(t))
			}
		}
		leading := func(build func()) {
			ui.Row(c).Width(clientui.Space16).Height(clientui.Space16).Shrink(0).
				Center().Children(build)
		}
		servers := d.core.Servers()
		for _, serverID := range servers {
			serverID := serverID
			state := clientkit.StateDisconnected
			if server, err := d.core.Server(serverID); err == nil {
				state = server.State()
			}
			name := d.serverDisplayName(serverID)
			connection := serverConnectionText(c, state)
			active := d.activeServerIs(serverID)
			row := item(m.RadioItem(active)).Label(name).Description(connection)
			highlight(row)
			row.Children(func() {
				leading(func() { serverStateDot(c, state) })
				ui.Text(c, name).Grow(1).Shrink(1).SingleLine()
				ui.Text(c, connection).FontSize(t.FontSize - 2).TextColor(t.TextMuted).
					Shrink(0).SingleLine()
				// The check rides the row's end in the quiet step, with its
				// 16-DIP slot kept on every server row so statuses line up.
				if active {
					ui.Icon(c, icons.Check).FontSize(16).TextColor(t.TextMuted).Shrink(0)
				} else {
					ui.Box(c).Width(clientui.Space16).Height(clientui.Space16).Shrink(0)
				}
			})
			if row.Clicked() {
				d.selectServer(serverID)
			}
		}
		if len(servers) > 0 {
			ui.Box(c).Height(clientui.Hairline).FillWidth().
				Margin(clientui.Space4, 0).Background(t.Border)
		}
		addLabel := msg(c, "shell.addServer", nil)
		add := item(m.Item()).Label(addLabel)
		highlight(add)
		add.Children(func() {
			leading(func() {
				ui.Icon(c, icons.Plus).FontSize(16).TextColor(t.Text).Shrink(0)
			})
			ui.Text(c, addLabel).Shrink(1).SingleLine()
		})
		if add.Clicked() {
			d.mu.Lock()
			d.settingsNav = settingsPage("servers")
			d.mu.Unlock()
			d.openSettings()
		}
	})
}

// serverStateDotStyle is a server list row's state dot look: the footer's
// state color, filled while the server is live and a hollow ring while it
// is not, so the state reads by shape as well as by color.
func serverStateDotStyle(t *ui.Theme, state clientkit.State) (color ui.Color, filled bool) {
	return stateDotColor(t, state), state == clientkit.StateLive
}

// serverStateDot draws one server list row's state dot.
func serverStateDot(c *ui.Context, state clientkit.State) {
	color, filled := serverStateDotStyle(c.Theme(), state)
	dot := ui.Box(c).Width(6).Height(6).Radius(3)
	if filled {
		dot.Background(color)
		return
	}
	dot.BorderWidth(1).BorderColor(color)
}

// serverDisplayName is a server switcher label: a name the shell recorded,
// or the registry's, or a short identity.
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

// activeServerIs reports whether the server menu entry is active.
func (d *Desktop) activeServerIs(serverID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.activeServerID == serverID
}

// stateDotColor maps a connection state to a server dot's color: the
// sidebar footer's dot and every server menu row use the same mapping.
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

// headerLeading is the header's left padding: while the sidebar is too
// narrow to hold the traffic lights and the sidebar action, the title keeps
// their room. A window with its system title bar shows neither, and keeps
// the design's 18.
func headerLeading(c *ui.Context, sidebarWidth float32) float32 {
	bar := c.TitleBar()
	if bar.Height == 0 {
		return headerInset
	}
	leadingEnd := bar.Left + 8 + sidebarToggleSize + 12
	if gap := leadingEnd - sidebarWidth; gap > headerInset {
		return gap
	}
	return headerInset
}

// sidebarToggle floats the sidebar action beside the macOS traffic lights,
// where the hidden title bar keeps the window's controls. It stays at the
// same spot as the sidebar closes, so the action that closed it reopens it.
func (d *Desktop) sidebarToggle(c *ui.Context) {
	bar := c.TitleBar()
	x := bar.Left + 8
	if x < 12 {
		x = 12 // full screen: no traffic lights to sit beside
	}
	label := d.sidebarToggleLabel(c)
	toggle := clientui.QuietIcon(c, "sidebar-toggle", label, label, icons.PanelLeft)
	toggle.Absolute().Top((headerHeight - sidebarToggleSize) / 2).Left(x).ZIndex(10)
	if toggle.Clicked() {
		d.toggleSidebar()
	}
}

// sidebarHeaderToggle is the sidebar action in the header's leading edge on
// platforms whose system title bar leaves no top-left band for one.
func (d *Desktop) sidebarHeaderToggle(c *ui.Context) {
	label := d.sidebarToggleLabel(c)
	if clientui.QuietIcon(c, "sidebar-toggle", label, label, icons.PanelLeft).Clicked() {
		d.toggleSidebar()
	}
}

// sidebarToggleLabel names the action and its tooltip: it collapses the
// open sidebar, and expands the closed one.
func (d *Desktop) sidebarToggleLabel(c *ui.Context) string {
	d.mu.Lock()
	open := d.sidebarOpen
	d.mu.Unlock()
	if open {
		return msg(c, "shell.collapseSidebar", nil)
	}
	return msg(c, "shell.expandSidebar", nil)
}

// toggleSidebar closes or opens the sidebar; the view animates the width.
func (d *Desktop) toggleSidebar() {
	d.mu.Lock()
	d.sidebarOpen = !d.sidebarOpen
	d.mu.Unlock()
}

// sidebar follows ZCode's default project view: one new-session action, an
// on-demand filter, collapsible projects, and a compact server footer.
func (d *Desktop) sidebar(c *ui.Context, width float32) {
	ui.Themed(c, clientui.SidebarTheme(c.Theme())).FillHeight().Children(func() {
		t := c.Theme()
		bar := c.TitleBar()
		ui.Column(c.Key("sidebar")).Width(width).FillHeight().Clip().
			Label(msg(c, "shell.sidebar.label", nil)).Background(t.Background).
			BorderWidth(0, sidebarBorderWidth, 0, 0).BorderColor(t.Border).
			Children(func() {
				// The content keeps its full width while the shell animates
				// the sidebar's width: rows clip at the moving edge instead
				// of reflowing into narrow columns. The border is part of
				// the outer box, so the inside keeps its pre-animation
				// width and the shared 8 lane stays 9 from the edge.
				ui.Column(c).Width(sidebarWidth - sidebarBorderWidth).FillHeight().Children(func() {
					server, _, ok := d.activeServer()
					// A hidden title bar leaves the traffic lights over the
					// sidebar's top edge. A band as tall as the content header
					// keeps the first row and the sidebar action clear of
					// them, and dragging it moves the window as the system's
					// bar would; in full screen no band is needed.
					if bar.Height > 0 {
						ui.Row(c).Height(headerHeight).FillWidth().DragWindow()
					}
					d.sidebarPrimary(c, ok)
					d.sidebarListHeader(c)
					ui.Scroll(c.Key("session-list")).Grow(1).Children(func() {
						ui.Column(c).Gap(12).Padding(0, 0, 12, 0).Children(func() {
							if !ok {
								ui.Text(c, msg(c, "shell.noServer", nil)).TextColor(t.TextMuted).
									FontSize(12).Padding(0, 16)
								return
							}
							workspaces := server.Workspaces()
							rows := d.sidebarSessions(server.Summaries(), clientui.PendingBySession(server, d.core))
							d.projectsSection(c, server, workspaces, rows)
							d.tasksSection(c, rows)
						})
					})
					d.sidebarFeedback(c)
					d.sidebarFooter(c)
				})
			})
	})
}

func (d *Desktop) sidebarPrimary(c *ui.Context, connected bool) {
	t := c.Theme()
	d.mu.Lock()
	automationsOpen := d.automationsOpen
	d.mu.Unlock()
	ui.Column(c).Padding(12, 8).Gap(4).Children(func() {
		label := msg(c, "shell.newSession", nil)
		if d.sessionCreating {
			label = msg(c, "sidebar.creatingSession", nil)
		}
		row := clientui.QuietRow(c, "new-session", false, func() {
			if d.sessionCreating {
				ui.Spinner(c).Label(label).TextColor(t.TextMuted)
			} else {
				ui.Icon(c, icons.MessageCirclePlus).FontSize(16).TextColor(t.Text)
			}
			ui.Text(c, label).Grow(1).SingleLine()
			if !d.sessionCreating {
				ui.Text(c, sidebarNewSessionShortcut()).FontSize(12).TextColor(t.TextMuted)
			}
		}).Height(32).Disabled(!connected || d.sessionCreating)
		row.Label(label)
		if row.Clicked() {
			d.createDefaultSession()
		}
		scheduledLabel := msg(c, "shell.automations", nil)
		scheduled := clientui.QuietRow(c, "automations-entry", automationsOpen, func() {
			ui.Icon(c, icons.CalendarClock).FontSize(16).TextColor(t.Text)
			ui.Text(c, scheduledLabel).Grow(1).SingleLine()
		}).Height(32).Disabled(!connected)
		scheduled.Label(scheduledLabel)
		if scheduled.Clicked() && connected {
			d.openAutomations()
		}
	})
}

func (d *Desktop) sidebarListHeader(c *ui.Context) {
	t := c.Theme()
	// The divider is the block's top edge, so the padding above the title
	// is what centers it between the divider and the Projects section.
	ui.Column(c).Padding(8, 8, 0, 8).Gap(4).
		BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
		// The search action and its filter are one focus group: pressing
		// the action to dismiss the filter must not read as the focus
		// leaving it, or the action's click would reopen what the focus
		// loss just closed.
		group := ui.Column(c.Key("session-search-group")).Gap(4)
		group.Children(func() {
			ui.Row(c).Height(28).Gap(4).AlignItems(ui.Center).Children(func() {
				ui.Text(c, msg(c, "sidebar.sessionList", nil)).TextColor(t.TextMuted).Grow(1).
					SingleLine().Padding(0, 8)
				if clientui.QuietIcon(c, "session-search", msg(c, "shell.searchSessions", nil),
					msg(c, "shell.searchSessions", nil), icons.Search).Clicked() {
					d.filterOpen = !d.filterOpen
					if !d.filterOpen {
						d.filter = ""
					}
				}
			})
			if d.filterOpen {
				ui.TextInput(c.Key("session-filter"), &d.filter).
					Placeholder(msg(c, "shell.searchSessions", nil)).
					Label(msg(c, "shell.filterSessions", nil)).AutoFocus().
					OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyEscape {
							d.filter = ""
							d.filterOpen = false
							return true
						}
						return false
					})
				if group.FocusLeft() && strings.TrimSpace(d.filter) == "" {
					d.filterOpen = false
				}
			}
		})
	})
}

// sidebarSessions maps the server's session list to sidebar rows. A session
// whose generated title has not arrived shows the first message's excerpt;
// an active session with no server title falls back to its projection. counts
// carries the server's per-session pending asks, shared with the badge.
func (d *Desktop) sidebarSessions(summaries []clientcore.Session, counts map[string]int) []groupSession {
	rows := make([]groupSession, 0, len(summaries))
	_, active, hasActive := d.activeSession()
	for _, summary := range summaries {
		id := string(summary.ID)
		title := summary.Title
		if title != "" {
			delete(d.titleHints, id)
		} else {
			title = d.titleHints[id]
			if title == "" && hasActive && string(active.Session.ID) == id {
				title = clientui.SessionExcerpt(active.FirstUserText())
			}
		}
		parent := ""
		if value, ok := summary.ParentID.Get(); ok {
			parent = string(value)
		}
		if parent != "" {
			// Subagent child sessions live in the right side pane as
			// read-only tabs, never as rows in the left session tree.
			continue
		}
		depth := 0
		if value, ok := summary.Depth.Get(); ok {
			depth = int(value)
		}
		rows = append(rows, groupSession{
			ID:        id,
			Title:     title,
			Status:    string(summary.Status),
			Workspace: string(summary.WorkspaceID),
			Directory: summary.Directory,
			Parent:    parent,
			Depth:     depth,
			Updated:   summary.Updated,
			Pending:   counts[id],
			Unread:    clientui.SessionUnread(summary),
			Worktree:  summary.WorktreeRoot.Or("") != "",
		})
	}
	return rows
}

func (d *Desktop) projectsSection(c *ui.Context, server *clientcore.ServerCore, workspaces []clientcore.Workspace, rows []groupSession) {
	t := c.Theme()
	collapsed := d.projectsCollapsed && strings.TrimSpace(d.filter) == ""
	section := ui.Row(c.Key("projects-section")).Height(28).Gap(4).AlignItems(ui.Center)
	actionsVisible := section.Hovered() || section.FocusWithin()
	section.Children(func() {
		header := ui.ButtonBase(c.Key("projects-toggle")).Height(28).Grow(1).
			Justify(ui.Start).AlignItems(ui.Center).Gap(4).Padding(0, 8)
		header.Children(func() {
			ui.Text(c, msg(c, "sidebar.projects", nil)).TextColor(t.TextMuted).SingleLine()
			if actionsVisible {
				icon := icons.ChevronDown
				if collapsed {
					icon = icons.ChevronRight
				}
				ui.Icon(c, icon).FontSize(14).TextColor(t.TextMuted)
			}
		})
		if header.Clicked() {
			d.projectsCollapsed = !d.projectsCollapsed
		}
		if actionsVisible && len(workspaces) > 0 {
			label := msg(c, "sidebar.expandAll", nil)
			icon := icons.ChevronRight
			if d.anyProjectExpanded(workspaces) {
				label = msg(c, "sidebar.collapseAll", nil)
				icon = icons.ChevronDown
			}
			if clientui.QuietIcon(c, "projects-toggle-all", label, label, icon).Clicked() {
				d.toggleAllProjects(workspaces)
			}
		}
		if actionsVisible || len(workspaces) == 0 {
			label := msg(c, "shell.addProject", nil)
			// The section row has no horizontal padding, so the trailing icon
			// carries the sidebar's 8 inset itself — the same lane as the
			// search and settings actions.
			if clientui.QuietIcon(c, "add-workspace", label, label, icons.Plus).
				MarginRight(8).Clicked() {
				d.quickAddWorkspace()
			}
		}
	})
	if collapsed {
		return
	}
	if len(workspaces) == 0 {
		ui.Column(c).Gap(4).Padding(4, 16).Children(func() {
			ui.Text(c, msg(c, "shell.noProjects", nil)).FontSize(12)
			ui.Text(c, msg(c, "shell.noProjects.hint", nil)).TextColor(t.TextMuted).FontSize(12)
		})
		return
	}
	shown := 0
	for _, workspace := range workspaces {
		workspace := workspace
		members, visible := d.visibleWorkspaceSessions(workspace, workspaceSessions(rows, string(workspace.ID)))
		if !visible {
			continue
		}
		shown++
		d.projectGroup(c, server, workspace, members)
	}
	if shown == 0 && len(filterSessionRows(workspaceSessions(rows, string(clientcore.LooseWorkspaceID)), d.filter)) == 0 {
		ui.Column(c).Gap(4).Padding(4, 16).Children(func() {
			ui.Text(c, msg(c, "sidebar.noMatches", nil)).FontSize(12).TextColor(t.TextMuted)
			if clientui.QuietRow(c, "clear-session-filter", false, func() {
				ui.Text(c, msg(c, "sidebar.clearSearch", nil)).FontSize(12)
			}).Clicked() {
				d.filter = ""
			}
		})
	}
}

// tasksSection renders the loose tasks: sessions started without a project
// workspace. It mirrors the Projects section's header and row budget, with
// its own new-task action.
func (d *Desktop) tasksSection(c *ui.Context, rows []groupSession) {
	t := c.Theme()
	looseID := string(clientcore.LooseWorkspaceID)
	needle := strings.ToLower(strings.TrimSpace(d.filter))
	members := workspaceSessions(rows, looseID)
	visible := filterSessionRows(members, needle)
	if needle != "" && len(visible) == 0 {
		return
	}
	collapsed := d.tasksCollapsed && needle == ""
	section := ui.Row(c.Key("tasks-section")).Height(28).Gap(4).AlignItems(ui.Center)
	actionsVisible := section.Hovered() || section.FocusWithin()
	section.Children(func() {
		header := ui.ButtonBase(c.Key("tasks-toggle")).Height(28).Grow(1).
			Justify(ui.Start).AlignItems(ui.Center).Gap(4).Padding(0, 8)
		header.Children(func() {
			ui.Text(c, msg(c, "sidebar.tasks", nil)).TextColor(t.TextMuted).SingleLine()
			if actionsVisible {
				icon := icons.ChevronDown
				if collapsed {
					icon = icons.ChevronRight
				}
				ui.Icon(c, icon).FontSize(14).TextColor(t.TextMuted)
			}
		})
		if header.Clicked() {
			d.tasksCollapsed = !d.tasksCollapsed
		}
		if actionsVisible || len(members) == 0 {
			label := msg(c, "sidebar.newTask", nil)
			if clientui.QuietIcon(c, "tasks-new", label, label, icons.MessageCirclePlus).
				MarginRight(8).Disabled(d.sessionCreating).Clicked() {
				d.startDraft(looseID)
			}
		}
	})
	if collapsed {
		return
	}
	if len(members) == 0 {
		ui.Column(c).Gap(4).Padding(4, 16).Children(func() {
			ui.Text(c, msg(c, "sidebar.noTasks", nil)).TextColor(t.TextMuted).FontSize(12)
		})
		return
	}
	roots := rootSessions(visible)
	limit := d.wsLimit[looseID]
	if limit == 0 {
		limit = 5
	}
	if needle != "" {
		limit = len(roots)
	}
	shown := roots
	if len(shown) > limit {
		shown = shown[:limit]
	}
	ui.Column(c.Key("tasks-list")).Gap(2).Padding(0, 8).Children(func() {
		d.sessionTree(c, visible, shown, 0)
		if len(roots) > limit {
			if clientui.QuietRow(c, "tasks-more", false, func() {
				ui.Text(c, msg(c, "sidebar.showMore", nil)).FontSize(12).TextColor(t.TextMuted)
			}).Clicked() {
				if d.wsLimit == nil {
					d.wsLimit = map[string]int{}
				}
				d.wsLimit[looseID] = limit + 5
			}
		}
	})
}

func (d *Desktop) sidebarFeedback(c *ui.Context) {
	text, danger := d.sidebarNotice, false
	if d.sidebarError != "" {
		text, danger = d.sidebarError, true
	}
	if text == "" {
		return
	}
	t := c.Theme()
	color := t.TextMuted
	role := ui.RoleStatus
	if danger {
		color = t.Danger
		role = ui.RoleAlert
	}
	dismiss := msg(c, "shell.dismissNotice", nil)
	if danger {
		dismiss = msg(c, "sidebar.dismissError", nil)
	}
	ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(4, 8).Role(role).Label(text).Children(func() {
		ui.Text(c, text).TextColor(color).FontSize(12).Grow(1)
		if clientui.QuietIcon(c, "sidebar-feedback-dismiss", dismiss, dismiss, icons.Close).Clicked() {
			d.sidebarError = ""
			d.sidebarNotice = ""
		}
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
	Directory string
	Parent    string
	Depth     int
	Updated   int64
	// Pending is the session's waiting approval/question count; only the
	// session rows show it, never the project rows.
	Pending int
	// Unread reports the server's unread marker: the newest completion the
	// user has not opened.
	Unread bool
	// Worktree reports the session's cwd lives in a managed worktree.
	Worktree bool
}

// newerSession reports whether a sorts after b: the newer update wins, an
// active session over an idle one.
func newerSession(a, b groupSession) bool {
	if a.Updated != b.Updated {
		return a.Updated > b.Updated
	}
	return a.ID > b.ID
}

func (d *Desktop) visibleWorkspaceSessions(workspace clientcore.Workspace, members []groupSession) ([]groupSession, bool) {
	needle := strings.ToLower(strings.TrimSpace(d.filter))
	if needle == "" || strings.Contains(strings.ToLower(workspace.Name), needle) {
		return members, true
	}
	visible := filterSessionRows(members, needle)
	return visible, len(visible) > 0
}

// filterSessionRows narrows one workspace's rows by the sidebar filter. A
// row stays when its own title matches or when a descendant matches, so the
// ancestor chain of a matching child remains visible.
func filterSessionRows(members []groupSession, filter string) []groupSession {
	needle := strings.ToLower(strings.TrimSpace(filter))
	if needle == "" {
		return members
	}
	byID := make(map[string]groupSession, len(members))
	for _, session := range members {
		byID[session.ID] = session
	}
	included := map[string]bool{}
	for _, session := range members {
		if !strings.Contains(strings.ToLower(session.Title), needle) {
			continue
		}
		for current := session; ; {
			if included[current.ID] {
				break
			}
			included[current.ID] = true
			parent, ok := byID[current.Parent]
			if current.Parent == "" || !ok {
				break
			}
			current = parent
		}
	}
	visible := make([]groupSession, 0, len(included))
	for _, session := range members {
		if included[session.ID] {
			visible = append(visible, session)
		}
	}
	return visible
}

func (d *Desktop) anyProjectExpanded(workspaces []clientcore.Workspace) bool {
	for _, workspace := range workspaces {
		if !d.wsCollapsed[string(workspace.ID)] {
			return true
		}
	}
	return false
}

func (d *Desktop) toggleAllProjects(workspaces []clientcore.Workspace) {
	collapsed := d.anyProjectExpanded(workspaces)
	if d.wsCollapsed == nil {
		d.wsCollapsed = map[string]bool{}
	}
	for _, workspace := range workspaces {
		d.wsCollapsed[string(workspace.ID)] = collapsed
	}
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

// projectGroup renders the project row, its floating menus and its sessions.
func (d *Desktop) projectGroup(c *ui.Context, server *clientcore.ServerCore, workspace clientcore.Workspace, members []groupSession) {
	t := c.Theme()
	id := string(workspace.ID)
	collapsed := d.wsCollapsed[id] && strings.TrimSpace(d.filter) == ""
	menuOpen := sidebarMenuState(&d.wsMenuOpen, id)
	ui.Column(c.Key("ws-"+id)).Gap(2).Padding(0, 8).Children(func() {
		if d.wsRename == id {
			d.projectRenameRow(c, server, workspace)
		} else {
			row := clientui.ProjectRow(c, clientui.ProjectRowOptions{
				Key: id, Name: workspace.Name, Root: workspace.Root,
				Active:   *menuOpen,
				OnToggle: func() { d.toggleProject(id) },
				Actions: func() {
					more := clientui.QuietIcon(c, "ws-more-"+id, msg(c, "sidebar.projectMenu", nil),
						msg(c, "sidebar.projectMenu", nil), icons.Ellipsis)
					more.PopoverMenuButton(func(m *ui.Menu) {
						d.projectManagementMenu(c, m, server, workspace)
					}, clientui.SidebarMenuButtonOptions(t, menuOpen))
					newLabel := msg(c, "shell.newSessionIn", map[string]any{"workspace": workspace.Name})
					if clientui.QuietIcon(c, "ws-new-"+id, newLabel, newLabel, icons.MessageCirclePlus).
						Disabled(d.sessionCreating).Clicked() {
						d.startDraft(id)
					}
				},
			})
			row.PopoverMenu(func(m *ui.Menu) {
				d.projectContextMenu(c, m, server, workspace)
			}, clientui.SidebarContextMenuOptions(t))
		}
		if collapsed {
			return
		}
		roots := rootSessions(members)
		d.worktreeCreatingRows(c, id)
		if len(roots) == 0 {
			ui.Text(c, msg(c, "sidebar.noSessions", nil)).FontSize(12).TextColor(t.TextMuted).
				Padding(4, 12)
			return
		}
		limit := d.wsLimit[id]
		if limit == 0 {
			limit = 5
		}
		if strings.TrimSpace(d.filter) != "" {
			limit = len(roots)
		}
		shown := roots
		if len(shown) > limit {
			shown = shown[:limit]
		}
		d.sessionTree(c, members, shown, 0)
		if len(roots) > limit {
			if clientui.QuietRow(c, "ws-more-sessions-"+id, false, func() {
				ui.Text(c, msg(c, "sidebar.showMore", nil)).FontSize(12).TextColor(t.TextMuted)
			}).Clicked() {
				if d.wsLimit == nil {
					d.wsLimit = map[string]int{}
				}
				d.wsLimit[id] = limit + 5
			}
		}
	})
}

func sidebarMenuState(menus *map[string]*bool, id string) *bool {
	if *menus == nil {
		*menus = map[string]*bool{}
	}
	if (*menus)[id] == nil {
		(*menus)[id] = new(bool)
	}
	return (*menus)[id]
}

func (d *Desktop) projectContextMenu(c *ui.Context, m *ui.Menu, server *clientcore.ServerCore, workspace clientcore.Workspace) {
	id := string(workspace.ID)
	if m.Item(msg(c, "shell.newSessionIn", map[string]any{"workspace": workspace.Name})).
		Disabled(d.sessionCreating).Chosen() {
		d.startDraft(id)
	}
	if m.Item(msg(c, "sidebar.viewFiles", nil)).Chosen() {
		d.showWorkspaceFiles(id)
	}
	m.Separator()
	d.projectManagementMenu(c, m, server, workspace)
}

func (d *Desktop) projectManagementMenu(c *ui.Context, m *ui.Menu, server *clientcore.ServerCore, workspace clientcore.Workspace) {
	id := string(workspace.ID)
	if m.Item(msg(c, "sidebar.renameProject", nil)).ID("rename-" + id).Chosen() {
		d.wsRename = id
		d.wsRenameDraft = workspace.Name
		d.clearProjectDelete()
	}
	if m.Item(msg(c, "sidebar.changeFolder", nil)).ID("folder-" + id).Chosen() {
		d.mu.Lock()
		d.settingsNav = settingsPage("workspaces")
		d.mu.Unlock()
		d.startWorkspaceRelocation(workspace)
		d.openSettings()
	}
	if m.Item(msg(c, "sidebar.copyProjectPath", nil)).ID("copy-" + id).Chosen() {
		d.copySidebarText(c, workspace.Root)
	}
	if m.Item(msg(c, "sidebar.manageProjects", nil)).ID("manage-" + id).Chosen() {
		d.mu.Lock()
		d.settingsNav = settingsPage("workspaces")
		d.mu.Unlock()
		d.openSettings()
	}
	m.Separator()
	if m.Item(msg(c, "sidebar.deleteProject", nil)).ID("delete-" + id).Danger().Chosen() {
		d.wsRename = ""
		d.requestProjectDelete(workspace)
	}
}

// requestProjectDelete opens the project delete's confirmation dialog.
func (d *Desktop) requestProjectDelete(workspace clientcore.Workspace) {
	d.wsDelete = workspace
	d.wsDeleteOpen = true
}

// clearProjectDelete dismisses the project delete's dialog.
func (d *Desktop) clearProjectDelete() {
	d.wsDelete = clientcore.Workspace{}
	d.wsDeleteOpen = false
}

// deleteDialogsView shows the sidebar's delete confirmations as modal
// dialogs over the window. The rows themselves stay plain; a menu action
// opens the dialog instead of growing the sidebar under the row.
func (d *Desktop) deleteDialogsView(c *ui.Context) {
	if d.wsDeleteOpen {
		d.projectDeleteDialog(c)
	}
	if d.sessionDeleteOpen {
		d.sessionDeleteDialog(c)
	}
}

// projectDeleteDialog is the project delete's confirmation: a dialog that
// names the project and what goes with it. Cancel takes the focus, so the
// destructive action is never the default.
func (d *Desktop) projectDeleteDialog(c *ui.Context) {
	t := c.Theme()
	workspace := d.wsDelete
	title := msg(c, "sidebar.deleteProjectTitle", map[string]any{"name": workspace.Name})
	dialog, dismissed := clientui.Modal(c, "project-delete", d.wsDeleteOpen, func() {
		ui.Text(c, title).Bold().FontSize(15)
		ui.Text(c, msg(c, "sidebar.deleteProjectBody", nil)).FontSize(13).TextColor(t.TextMuted)
		ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
			if ui.Button(c, msg(c, "common.cancel", nil)).AutoFocus().Clicked() {
				d.clearProjectDelete()
			}
			if ui.Button(c, msg(c, "common.delete", nil)).TextColor(t.Danger).Clicked() {
				d.deleteProject(workspace)
			}
		})
	})
	dialog.Width(confirmDialogWidth).Label(title)
	if dismissed {
		d.clearProjectDelete()
	}
}

// projectRenameRow is the project rename's inline editor.
func (d *Desktop) projectRenameRow(c *ui.Context, server *clientcore.ServerCore, workspace clientcore.Workspace) {
	input := ui.TextInput(c.Key("ws-rename-input"), &d.wsRenameDraft).Grow(1).Height(32).
		Label(msg(c, "sidebar.projectName", nil)).AutoFocus().
		OnTextKey(func(k ui.TextKey) bool {
			switch k.Key {
			case ui.KeyEnter:
				d.saveProjectRename(server, workspace)
				return true
			case ui.KeyEscape:
				d.wsRename = ""
				return true
			}
			return false
		})
	if input.FocusLeft() {
		d.saveProjectRename(server, workspace)
	}
}

// saveProjectRename applies the draft through the connection, off the UI
// thread; the workspace event closes the row.
func (d *Desktop) saveProjectRename(server *clientcore.ServerCore, workspace clientcore.Workspace) {
	name := strings.TrimSpace(d.wsRenameDraft)
	d.wsRename = ""
	if name == "" || name == workspace.Name {
		return
	}
	d.sidebarError = ""
	go func() {
		if _, err := server.Connection().UpdateWorkspace(context.Background(), workspace.ID,
			clientcore.UpdateWorkspaceName(workspace.Revision, name)); err != nil {
			d.onMain(func() { d.sidebarError = err.Error() })
		}
	}()
}

// deleteProject deletes the project's managed state, off the UI thread.
func (d *Desktop) deleteProject(workspace clientcore.Workspace) {
	d.clearProjectDelete()
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	d.sidebarError = ""
	d.discardDraft(string(workspace.ID))
	for _, session := range server.Summaries() {
		if session.WorkspaceID == workspace.ID {
			delete(d.titleHints, string(session.ID))
		}
	}
	d.mu.Lock()
	activeID := d.activeSessionID
	d.mu.Unlock()
	clearActive := false
	for _, session := range server.Summaries() {
		if string(session.ID) == activeID && session.WorkspaceID == workspace.ID {
			clearActive = true
			break
		}
	}
	go func() {
		if err := server.Connection().DeleteWorkspace(context.Background(), workspace.ID); err != nil {
			d.onMain(func() { d.sidebarError = err.Error() })
			return
		}
		d.onMain(func() {
			if clearActive {
				d.mu.Lock()
				if d.activeSessionID == activeID {
					d.activeSessionID = ""
				}
				d.mu.Unlock()
				d.composer.Reset()
				d.clearSheet()
				d.saveNavigationAsync()
			}
			d.mu.Lock()
			if d.panelWorkspace == string(workspace.ID) {
				d.panelWorkspace = ""
				d.filesPanel = nil
			}
			d.mu.Unlock()
		})
	}()
}

// toggleProject opens or closes one project's session list.
func (d *Desktop) toggleProject(id string) {
	if d.wsCollapsed == nil {
		d.wsCollapsed = map[string]bool{}
	}
	d.wsCollapsed[id] = !d.wsCollapsed[id]
}

// sessionRow builds one selectable row with a context menu.
func (d *Desktop) sessionRow(c *ui.Context, session groupSession, depth int) {
	t := c.Theme()
	d.mu.Lock()
	selected := d.activeSessionID == session.ID
	d.mu.Unlock()
	label := session.Title
	if label == "" {
		label = msg(c, "shell.untitled", nil)
	}
	if d.sessionRename == session.ID {
		d.sessionRenameRow(c, session, label)
		return
	}
	ui.Column(c.Key("ses-" + session.ID)).Gap(2).Children(func() {
		row := clientui.SessionRow(c, clientui.SessionRowOptions{
			Key: session.ID, Title: label, Status: session.Status,
			RelativeTime: sidebarRelativeTime(c, session.Updated), Depth: depth,
			Selected: selected, RunningRing: true, Pending: session.Pending,
			Unread: session.Unread, Worktree: session.Worktree,
			OnOpen: func() { d.selectSession(session.ID) },
			OnRename: func() {
				d.sessionRename = session.ID
				d.sessionRenameDraft = session.Title
				d.clearSessionDelete()
			},
		})
		row.PopoverMenu(func(m *ui.Menu) {
			d.sessionActionMenu(c, m, session)
		}, clientui.SidebarContextMenuOptions(t))
	})
}

func (d *Desktop) sessionActionMenu(c *ui.Context, m *ui.Menu, session groupSession) {
	if m.Item(msg(c, "sidebar.renameSession", nil)).ID("rename-" + session.ID).Chosen() {
		d.sessionRename = session.ID
		d.sessionRenameDraft = session.Title
		d.clearSessionDelete()
	}
	if m.Item(msg(c, "sidebar.viewFiles", nil)).ID("files-" + session.ID).Chosen() {
		d.mu.Lock()
		selected := d.activeSessionID == session.ID
		d.mu.Unlock()
		if !selected {
			d.selectSession(session.ID)
		}
		d.showWorkspaceFiles(session.Workspace)
	}
	m.Separator()
	copyDirectory := m.Item(msg(c, "sidebar.copySessionDirectory", nil)).
		ID("copy-directory-" + session.ID).Disabled(session.Directory == "")
	if session.Directory == "" {
		copyDirectory.Tooltip(msg(c, "sidebar.noSessionDirectory", nil))
	}
	if copyDirectory.Chosen() {
		d.copySidebarText(c, session.Directory)
	}
	if m.Item(msg(c, "sidebar.copySessionID", nil)).ID("copy-id-" + session.ID).Chosen() {
		d.copySidebarText(c, session.ID)
	}
	m.Separator()
	deleteItem := m.Item(msg(c, "sidebar.deleteSession", nil)).ID("delete-" + session.ID).
		Danger().Disabled(session.Status == "busy")
	if session.Status == "busy" {
		deleteItem.Tooltip(msg(c, "sidebar.deleteBusy", nil))
	}
	if deleteItem.Chosen() {
		d.sessionRename = ""
		d.requestSessionDelete(session)
	}
}

// requestSessionDelete opens the session delete's confirmation dialog.
func (d *Desktop) requestSessionDelete(session groupSession) {
	d.sessionDelete = session
	d.sessionDeleteOpen = true
}

// clearSessionDelete dismisses the session delete's dialog.
func (d *Desktop) clearSessionDelete() {
	d.sessionDelete = groupSession{}
	d.sessionDeleteOpen = false
}

// sessionDeleteDialog is the session delete's confirmation: a dialog naming
// the session and what is lost, with the focus on Cancel. A session that
// started running while the dialog was open cannot be deleted.
func (d *Desktop) sessionDeleteDialog(c *ui.Context) {
	t := c.Theme()
	session := d.sessionDelete
	label := session.Title
	if label == "" {
		label = msg(c, "shell.untitled", nil)
	}
	title := msg(c, "sidebar.deleteSessionTitle", map[string]any{"title": label})
	dialog, dismissed := clientui.Modal(c, "session-delete", d.sessionDeleteOpen, func() {
		ui.Text(c, title).Bold().FontSize(15)
		ui.Text(c, msg(c, "sidebar.deleteSessionBody", nil)).FontSize(13).TextColor(t.TextMuted)
		ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
			if ui.Button(c, msg(c, "common.cancel", nil)).AutoFocus().Clicked() {
				d.clearSessionDelete()
			}
			confirm := ui.Button(c, msg(c, "common.delete", nil)).TextColor(t.Danger)
			if session.Status == "busy" {
				confirm = confirm.Disabled(true)
				clientui.Tooltip(c, confirm, msg(c, "sidebar.deleteBusy", nil))
			}
			if confirm.Clicked() {
				d.deleteSession(session)
			}
		})
	})
	dialog.Width(confirmDialogWidth).Label(title)
	if dismissed {
		d.clearSessionDelete()
	}
}

// sessionRenameRow is the session rename's inline editor.
func (d *Desktop) sessionRenameRow(c *ui.Context, session groupSession, label string) {
	input := ui.TextInput(c.Key("ses-rename-input"), &d.sessionRenameDraft).Grow(1).Height(32).
		Label(msg(c, "sidebar.renameSession", nil)).Placeholder(label).AutoFocus().
		OnTextKey(func(k ui.TextKey) bool {
			switch k.Key {
			case ui.KeyEnter:
				d.saveSessionRename(session)
				return true
			case ui.KeyEscape:
				d.sessionRename = ""
				return true
			}
			return false
		})
	if input.FocusLeft() {
		d.saveSessionRename(session)
	}
}

// saveSessionRename applies the draft through the connection, off the UI
// thread; the session event closes the row.
func (d *Desktop) saveSessionRename(session groupSession) {
	title := strings.TrimSpace(d.sessionRenameDraft)
	d.sessionRename = ""
	if title == "" || title == session.Title {
		return
	}
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	d.sidebarError = ""
	go func() {
		if _, err := server.Connection().UpdateSession(context.Background(),
			clientcore.ParseID(session.ID), clientcore.UpdateSessionTitle(title)); err != nil {
			d.onMain(func() { d.sidebarError = err.Error() })
		}
	}()
}

// deleteSession deletes one session, off the UI thread. Deleting the open one
// closes it.
func (d *Desktop) deleteSession(session groupSession) {
	d.clearSessionDelete()
	if session.Status == "busy" {
		return
	}
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	id := session.ID
	d.sidebarError = ""
	go func() {
		if err := server.Connection().DeleteSession(context.Background(),
			clientcore.ParseID(id)); err != nil {
			d.onMain(func() { d.sidebarError = err.Error() })
			return
		}
		d.onMain(func() {
			d.mu.Lock()
			cleared := d.activeSessionID == id
			if cleared {
				d.activeSessionID = ""
			}
			d.mu.Unlock()
			delete(d.titleHints, id)
			if cleared {
				d.composer.Reset()
				d.clearSheet()
				// A deleted session returns to its workspace's draft, as the
				// reference layout does: deleting the last conversation must
				// not strand the user on a chooser page.
				if session.Workspace != "" {
					d.startDraft(session.Workspace)
				}
				d.saveNavigationAsync()
			}
		})
	}()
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

func (d *Desktop) sessionEmptyState(c *ui.Context) {
	t := c.Theme()
	d.mu.Lock()
	sessionID := d.activeSessionID
	d.mu.Unlock()
	opening := sessionID != ""
	ui.Column(c).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Padding(24, 24).Children(func() {
		ui.Column(c).MaxWidth(560).Gap(12).AlignItems(ui.Center).Children(func() {
			if opening {
				server, _, hasServer := d.activeServer()
				var syncErr error
				if hasServer {
					syncErr = server.SessionSyncError(clientcore.ParseID(sessionID))
				}
				timedOut := d.sessionOpenFor == sessionID && !d.sessionOpenSince.IsZero() &&
					time.Since(d.sessionOpenSince) >= sessionOpenTimeout
				if syncErr != nil || timedOut {
					ui.Text(c, msg(c, "shell.openFailed", nil)).Bold().FontSize(20)
					ui.Text(c, msg(c, "shell.openFailed.hint", nil)).TextColor(t.TextMuted).Justify(ui.Center)
					if syncErr != nil {
						ui.Text(c, syncErr.Error()).FontSize(12).TextColor(t.TextMuted).Justify(ui.Center)
					}
					if ui.PrimaryButton(c, msg(c, "shell.retry", nil)).Clicked() {
						if hasServer {
							// Re-asserting focus clears the error and respawns
							// a watcher that had ended; Foreground cuts any
							// backoff so a retrying watcher syncs now.
							_ = server.SetFocus(server.Focus())
							server.Connection().Foreground()
						}
						d.restartSessionOpenTimer()
					}
					return
				}
				ui.Text(c, msg(c, "shell.opening", nil)).Bold().FontSize(20)
				ui.Text(c, msg(c, "shell.opening.hint", nil)).TextColor(t.TextMuted)
				return
			}
			if _, _, ok := d.activeServer(); !ok {
				ui.Text(c, msg(c, "shell.connect", nil)).Bold().FontSize(20)
				ui.Text(c, msg(c, "shell.connect.hint", nil)).TextColor(t.TextMuted)
				if ui.PrimaryButton(c, msg(c, "shell.addServer", nil)).Clicked() {
					d.mu.Lock()
					d.settingsNav = settingsPage("servers")
					d.mu.Unlock()
					d.openSettings()
				}
				return
			}
			// A server with workspaces never reaches this branch: the view's
			// ensureDraft opens a draft first. What is left is the empty
			// server, where the only useful step is adding a project.
			ui.Text(c, msg(c, "shell.chooseWhere", nil)).Bold().FontSize(20)
			ui.Text(c, msg(c, "shell.chooseWhere.hint", nil)).
				TextColor(t.TextMuted).Justify(ui.Center)
			if ui.PrimaryButton(c, msg(c, "shell.addProject", nil)).Clicked() {
				d.quickAddWorkspace()
			}
		})
	})
}

// header is the content header: the session title and the review, terminal,
// and context-panel actions. Its band, inset, and icon actions follow ZCode's
// WorkspaceHeader, whose title row carries no state pill: the transcript's
// Working line and the sidebar's row indicator own the running state.
func (d *Desktop) header(c *ui.Context, sidebarWidth float32) {
	t := c.Theme()
	_, proj, open := d.activeSession()
	title := msg(c, "shell.header.fallback", nil)
	if open {
		title = d.sessionTitle(c, &proj)
	}
	ui.Row(c.Key("header")).Height(headerHeight).Padding(0, headerInset).PaddingLeft(headerLeading(c, sidebarWidth)).
		Gap(8).AlignItems(ui.Center).
		BorderWidth(0, 0, 1, 0).BorderColor(t.Border.Alpha(0.5)).DragWindow().
		Children(func() {
			// Without a macOS title bar there are no traffic lights to put
			// the sidebar action beside: it leads the header instead.
			if c.TitleBar().Height == 0 {
				d.sidebarHeaderToggle(c)
			}
			ui.Text(c, title).FontSize(14).FontWeight(600).SingleLine().
				MinWidth(48).MaxWidth(400).Shrink(1)
			ui.Spacer(c)
			if open {
				ui.Row(c).Gap(headerActionGap).AlignItems(ui.Center).Children(func() {
					headerAction(c, "review-changes", msg(c, "shell.reviewChanges", nil),
						icons.FileDiff, false, func() {
							d.openPaneWith(paneTabReview)
						})
					headerAction(c, "terminal-toggle", msg(c, "shell.toggleTerminal", nil),
						icons.Terminal, d.terminalVisible(), func() {
							d.toggleTerminalPanel()
						})
					// The panel toggle lives in the header only while the pane
					// is closed; once it is open, the pane's own strip carries
					// it, as the reference's header does.
					if !d.paneOpenNow() {
						headerAction(c, "context-panel-toggle", msg(c, "shell.togglePanel", nil),
							icons.PanelRight, false, func() {
								d.togglePane()
							})
					}
				})
			}
		})
}

// headerAction is one quiet icon action in the header's trailing group: the
// 28 DIP target, selected fill, and hover the reference toolbar uses.
func headerAction(c *ui.Context, key, label string, icon *ui.SVG, selected bool, action func()) {
	t := c.Theme()
	button := ui.ButtonBase(c.Key(key)).Width(headerActionSize).Height(headerActionSize).
		Radius(8).Center().Label(label)
	clientui.Tooltip(c, button, label)
	switch {
	case selected:
		button.Background(t.SurfaceHover)
	case button.Pressed():
		button.Background(t.SurfacePressed)
	case button.Hovered():
		button.Background(t.SurfaceHover)
	}
	button.Children(func() { ui.Icon(c, icon).FontSize(16).TextColor(t.Text) })
	if button.Clicked() {
		action()
	}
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
	ui.Row(c.Key("sheet-notice")).Gap(4).AlignItems(ui.Center).Justify(ui.Center).
		Padding(4, 0).Children(func() {
		pill := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(4, 8).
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
// and questions, the same exact counts the focused session's sidebar badge
// shows; the tray mirror sums the same source across servers. Unfocused
// sidebar badges count one per waiting session, the summary level's number.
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
	ui.Row(c.Key("pending-chip")).Gap(4).AlignItems(ui.Center).Justify(ui.Center).
		Padding(4, 0).Children(func() {
		pill := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(4, 8).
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
		d.composer.history = len(proj.Messages) > 0
		d.composer.todos = proj.Todos
		d.composer.activity = proj.Activity
		d.composer.pruneActivityPending()
	} else {
		// Nothing open: the composer still renders, sends to nothing.
		d.composer.running = false
		d.composer.history = false
		d.composer.todos = nil
		d.composer.activity = clientcore.SessionActivity{}
		d.composer.pruneActivityPending()
	}
	// Both status capsules hide under the failure banner, the reference's
	// !visibleError gate.
	d.composer.todoSuppressed = d.failureBannerVisible()
	d.syncComposerScope()
	if d.composerFlushPending {
		// The frame the debounced write asked for: persist what the draft
		// holds now, then re-arm when typing went on.
		d.composerFlushPending = false
		d.flushComposerDraft()
	}
	if !d.composerFlushPending && d.composerDraftDirty() {
		d.composerFlushPending = true
		c.After(draftFlushDelay)
	}
	// The toolbar's shortcuts, registered while the composer shows: Cmd and
	// Ctrl variants carry them across platforms, and overlays take their
	// keys first as the reference's do. The composer's own Esc — popover
	// close, then interrupt — lives in its view.
	c.OnWindowShortcut(ui.Cmd, ui.KeyM, d.composer.openModelPicker)
	c.OnWindowShortcut(ui.Ctrl, ui.KeyM, d.composer.openModelPicker)
	c.OnWindowShortcut(ui.Cmd, ui.KeyT, d.composer.cycleEffort)
	c.OnWindowShortcut(ui.Ctrl, ui.KeyT, d.composer.cycleEffort)
	d.composer.view(c, d.transcript.inset)
}

// selectServer makes a footer menu choice the active server.
func (d *Desktop) selectServer(serverID string) {
	d.closeAutomationsView()
	d.leaveDraft()
	d.mu.Lock()
	d.activeServerID = serverID
	d.activeSessionID = ""
	d.mu.Unlock()
	d.drafts = nil
	d.titleHints = nil
	d.filter = ""
	d.filterOpen = false
	d.wsRename = ""
	d.clearProjectDelete()
	d.sessionRename = ""
	d.clearSessionDelete()
	d.sidebarError = ""
	d.sidebarNotice = ""
	d.composer.Reset()
	d.composerScope = ""
	d.transcript = newTranscript()
	d.clearSheet()
	d.clearPanel()
	d.clearTerminals()
	d.saveNavigation()
}
