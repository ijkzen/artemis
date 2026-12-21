package mobileui

import (
	"context"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The session page: the title, the status and model line, the transcript,
// the composer badge and composer, the details sheet, and the action menu —
// revert and delete.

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
		queued := ok && len(pendingAsks(&proj)) > 1
		if !ask || queued {
			m.composerBadge(c)
		}
		m.failureBanner(c)
		if !ask {
			m.composerView(c)
		}
		width, _ := c.Size()
		if int(width) < tabletMinWidth {
			m.panelSheet(c)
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
		ui.Column(c).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Padding(24, 16).Children(func() {
			ui.Text(c, msg(c, "shell.draft.hint", nil)).TextColor(t.TextMuted).Justify(ui.Center)
		})
		m.composerView(c)
	})
}

// sessionHeader is the page's header, the desktop WorkspaceHeader's mobile
// twin (SHELL-01): a 48-DIP band with the back action, the session's title
// at 14 / 600 single-line, and the review action. The title row carries no
// status pill — the transcript's Working line and the session list's rows
// carry the state, as the reference has it.
func (m *Mobile) sessionHeader(c *ui.Context) {
	t := c.Theme()
	title := msg(c, "mobile.session.none", nil)
	if _, proj, ok := m.activeSession(); ok {
		title = m.sessionTitle(c, &proj)
	}
	backLabel := msg(c, "common.back", nil)
	reviewLabel := msg(c, "shell.reviewChanges", nil)
	ui.Row(c.Key("session-header")).Height(48).FillWidth().Padding(0, clientui.Space16).Gap(4).
		AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border.Alpha(0.5)).
		Children(func() {
			if clientui.QuietIcon(c, "session-back", backLabel, backLabel, icons.ArrowLeft,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.popRoute()
			}
			ui.Text(c, title).FontSize(14).FontWeight(600).Grow(1).SingleLine().MinWidth(48).Shrink(1)
			if clientui.QuietIcon(c, "session-review", reviewLabel, reviewLabel, icons.FileDiff,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.togglePanelTab(mobilePanelTabReview)
			}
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

// commitRevert commits the staged revert.
func (m *Mobile) commitRevert(sessionID, snapshot string) {
	m.clearMenu()
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		if err := server.Connection().CommitRevert(context.Background(),
			clientcore.ParseID(sessionID), clientcore.ParseID(snapshot)); err != nil {
			logf("commit the revert: %v", err)
		}
	}()
}

// clearRevert cancels the staged revert.
func (m *Mobile) clearRevert(sessionID string) {
	m.clearMenu()
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		if err := server.Connection().ClearRevert(context.Background(), clientcore.ParseID(sessionID)); err != nil {
			logf("clear the revert: %v", err)
		}
	}()
}
