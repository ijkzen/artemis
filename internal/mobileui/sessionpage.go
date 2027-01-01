package mobileui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The session page: the back/title/panel header, the transcript, the ask
// dock and composer. The context panel sheet mounts once at the shell root.

// sessionPageView builds the open session's page, or the workspace's draft
// page when the top route has no session yet.
func (m *Mobile) sessionPageView(c *ui.Context) {
	if top, active := m.draftActive(); active && string(top.workspace) != "" {
		m.draftPageView(c, top)
		return
	}
	// The ask dock mirrors the projection before the page builds, so a fresh
	// ask shows on its first frame.
	m.syncSheet()
	t := c.Theme()
	ui.Column(c.Key("session-page")).Fill().Background(t.Background).Children(func() {
		m.sessionHeader(c)
		ui.Column(c).Grow(1).FillWidth().Padding(0, clientui.Space16).Children(func() {
			if _, proj, ok := m.activeSession(); ok && proj.Stale {
				// A projection the core marked stale is not rendered as a
				// trusted transcript; the shell says so instead.
				m.staleNotice(c)
				return
			}
			m.transcriptView(c)
		})
		m.sheetNoticeView(c)
		// The ask card takes the composer's slot while a permission or
		// question waits, exactly as the reference hides its composer. The
		// badge stays up when more asks queue behind: the card cannot count
		// what it does not show.
		ask := m.sheetDockView(c)
		_, proj, ok := m.activeSession()
		readOnly := ok && !proj.Session.DirectoryAvailable.Or(true)
		queued := ok && len(pendingAsks(&proj)) > 1
		if (!ask || queued) && !readOnly {
			m.composerBadge(c)
		}
		m.failureBanner(c)
		if !ask {
			if readOnly {
				clientui.WorktreeReadOnlyBanner(c)
			} else {
				m.composerView(c, true)
			}
		}
	})
}

// draftPageView builds the new-session draft page: the platform top bar
// with the workspace's name under it, the explanation that the session
// appears after the first message, and the composer. It creates nothing on
// the server.
func (m *Mobile) draftPageView(c *ui.Context, top route) {
	t := c.Theme()
	backLabel := msg(c, "common.back", nil)
	ui.Column(c.Key("draft-page")).Fill().Background(t.Background).Children(func() {
		m.pageTitleBar(c, msg(c, "shell.newSession", nil),
			func() {
				if clientui.QuietIcon(c, "draft-back", backLabel, backLabel, icons.ArrowLeft,
					clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
					m.popRoute()
				}
			}, nil)
		server, _, ok := m.activeServer()
		name := ""
		if ok {
			name = m.workspaceName(c, server, top.workspace)
		}
		ui.Text(c, name).TextColor(t.TextMuted).FontSize(13).Padding(0, 16, 8, 16)
		serverOK := ok
		workspace := string(top.workspace)
		jobShown := false
		if serverOK {
			if _, hasJob := m.worktreesUI().controller.View(server, workspace); hasJob {
				jobShown = true
				ui.Column(c).Grow(1).FillWidth().Padding(16, 16, 0, 16).Children(func() {
					m.worktreeCreationCardView(c, server, workspace)
				})
			}
		}
		if !jobShown {
			ui.Column(c).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Padding(24, 16).Children(func() {
				ui.Text(c, msg(c, "shell.draft.hint", nil)).TextColor(t.TextMuted).Justify(ui.Center)
			})
			if serverOK && m.worktreeDraftAvailable(server, workspace) {
				ui.Column(c).FillWidth().Padding(0, clientui.Space16).Children(func() {
					m.worktreeDraftBarView(c, server, workspace)
				})
			}
			m.composerView(c, false)
		}
	})
}

// sessionHeader is the page's header, the desktop WorkspaceHeader's mobile
// twin (SHELL-01): a 48-DIP band with the back action, the session's title
// at 14 / 600 single-line, and the context-panel toggle. The title row
// carries no status pill — the transcript's Working line and the session
// list's rows carry the state, as the reference has it.
func (m *Mobile) sessionHeader(c *ui.Context) {
	t := c.Theme()
	title := msg(c, "mobile.session.none", nil)
	if _, proj, ok := m.activeSession(); ok {
		title = m.sessionTitle(c, &proj)
	}
	backLabel := msg(c, "common.back", nil)
	panelLabel := msg(c, "shell.togglePanel", nil)
	ui.Row(c.Key("session-header")).Height(48).FillWidth().Padding(0, clientui.Space16).Gap(4).
		AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border.Alpha(0.5)).
		Children(func() {
			if clientui.QuietIcon(c, "session-back", backLabel, backLabel, icons.ArrowLeft,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.popRoute()
			}
			ui.Text(c, title).FontSize(14).FontWeight(600).Grow(1).SingleLine().MinWidth(48).Shrink(1)
			if clientui.QuietIcon(c, "session-panel-toggle", panelLabel, panelLabel, icons.PanelRight,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.togglePanelLauncher()
			}
		})
}

// sessionSnapshotView renders the leaving session page during a router slide:
// its own session's title and messages with an independent ListState and a
// static composer strip, never touching foreground composer/ask state.
func (m *Mobile) sessionSnapshotView(c *ui.Context, sessionID string) {
	t := c.Theme()
	title := msg(c, "mobile.session.none", nil)
	entries := transcriptEntriesForSession(m, sessionID)
	if server, _, ok := m.activeServer(); ok {
		if proj, ok := server.Session(clientcore.ParseID(sessionID)); ok {
			title = m.sessionTitle(c, &proj)
		}
	}
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		m.sessionStaticHeader(c, title)
		ui.Column(c).Grow(1).FillWidth().Padding(0, clientui.Space16).Children(func() {
			tr := newMobileTranscript()
			tr.entries = entries
			m.transcriptViewWith(c, &tr)
		})
		m.staticComposerStrip(c)
	})
}

func transcriptEntriesForSession(m *Mobile, sessionID string) []clientui.TranscriptEntry {
	if server, _, ok := m.activeServer(); ok {
		if proj, ok := server.Session(clientcore.ParseID(sessionID)); ok {
			return transcriptEntries(&proj)
		}
	}
	return nil
}

func (m *Mobile) draftSnapshotView(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		m.sessionStaticHeader(c, msg(c, "shell.newSession", nil))
		ui.Column(c).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Padding(24, 16).Children(func() {
			ui.Text(c, msg(c, "shell.draft.hint", nil)).TextColor(t.TextMuted).Justify(ui.Center)
		})
		m.staticComposerStrip(c)
	})
}

func (m *Mobile) sessionStaticHeader(c *ui.Context, title string) {
	t := c.Theme()
	ui.Row(c).Height(48).FillWidth().Padding(0, clientui.Space16).Gap(4).
		AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border.Alpha(0.5)).
		Children(func() {
			ui.Icon(c, icons.ArrowLeft).FontSize(20).TextColor(t.Text)
			ui.Text(c, title).FontSize(14).FontWeight(600).Grow(1).SingleLine().MinWidth(48).Shrink(1)
			ui.Icon(c, icons.PanelRight).FontSize(20).TextColor(t.TextMuted)
		})
}

func (m *Mobile) staticComposerStrip(c *ui.Context) {
	t := c.Theme()
	ui.Box(c).FillWidth().Height(72).Padding(12, 16).Children(func() {
		ui.Box(c).Height(44).FillWidth().Radius(8).Background(t.Surface)
	})
}

// staleNotice is what the shell shows in place of a stale projection's
// transcript, and why.
func (m *Mobile) staleNotice(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("stale-notice")).MaxWidth(520).Gap(8).Padding(16, 12).
		Role(ui.RoleAlert).Label(msg(c, "shell.stale.title", nil)).Children(func() {
		ui.Text(c, msg(c, "shell.stale.title", nil)).TextColor(t.Danger).Bold()
		ui.Text(c, msg(c, "shell.stale.body", nil)).
			TextColor(t.TextMuted)
	})
}
