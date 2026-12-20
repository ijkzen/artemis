package mobileui

import (
	"context"
	"os"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The session page: the title, the status and model line, the transcript,
// the composer badge and composer, the details sheet, and the action menu —
// fork, export, revert, delete, and copy IDs.

// sessionPageView builds the open session's page, or the workspace's draft
// page when the top route has no session yet.
func (m *Mobile) sessionPageView(c *ui.Context) {
	if top, active := m.draftActive(); active && string(top.workspace) != "" {
		m.draftPageView(c, top)
		return
	}
	// The approval card mirrors the projection before the page builds, so a
	// fresh ask shows on its first frame.
	m.syncApproval()
	t := c.Theme()
	ui.Column(c.Key("session-page")).Fill().Background(t.Background).Children(func() {
		m.sessionHeader(c)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(0, clientui.Space16).FillWidth().Children(func() {
				if _, proj, ok := m.activeSession(); ok && proj.Stale {
					// A projection the core marked stale is not rendered as a
					// trusted transcript; the shell says so instead.
					m.staleNotice(c)
					return
				}
				m.transcriptView(c)
			})
		})
		m.failureBanner(c)
		// The approval card takes the composer's slot while a permission
		// waits, exactly as the reference hides its composer.
		if !m.approvalView(c) {
			m.composerView(c)
		}
		width, _ := c.Size()
		if int(width) < tabletMinWidth {
			m.detailsSheet(c)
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

// sessionHeader is the page's header: the platform top bar with the back
// action, the session's title, and the details and actions slots, with the
// status and model line under it.
func (m *Mobile) sessionHeader(c *ui.Context) {
	t := c.Theme()
	title := msg(c, "mobile.session.none", nil)
	model := ""
	status := ""
	if _, proj, ok := m.activeSession(); ok {
		title = m.sessionTitle(c, &proj)
		model = proj.Session.Model.Or("")
		status = clientui.SessionStatusText(c, string(proj.Session.Status))
	}
	backLabel := msg(c, "common.back", nil)
	detailsLabel := msg(c, "mobile.session.details", nil)
	actionsLabel := msg(c, "mobile.session.actions", nil)
	m.pageTitleBar(c, title,
		func() {
			if clientui.QuietIcon(c, "session-back", backLabel, backLabel, icons.ArrowLeft,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.popRoute()
			}
		},
		func() {
			if clientui.QuietIcon(c, "session-details", detailsLabel, detailsLabel, icons.PanelRight,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.toggleDetails()
			}
			if clientui.QuietIcon(c, "session-actions", actionsLabel, actionsLabel, icons.Ellipsis,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.toggleSessionMenu()
			}
		})
	ui.Row(c).Height(18).FillWidth().Padding(0, 16, 4, 16).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, status).TextColor(t.TextMuted).FontSize(12)
		if model != "" {
			ui.Text(c, model).TextColor(t.TextMuted).FontSize(12)
		}
	})
	m.sessionActionSheet(c)
}

// toggleDetails opens or closes the details sheet on a phone and toggles the
// right panel on a tablet.
func (m *Mobile) toggleDetails() {
	m.mu.Lock()
	m.detailsOpen = !m.detailsOpen
	m.mu.Unlock()
}

// toggleSessionMenu opens or closes the session page's action sheet.
func (m *Mobile) toggleSessionMenu() {
	if m.menuFor == "session" {
		m.menuFor = ""
	} else {
		m.menuFor = "session"
	}
	m.actionSheetOpen = true
}

// sessionActionSheet is the session page's actions: fork, export, revert,
// copy IDs, and delete — which confirms in its own named dialog. The
// worktree move waits for the feature's own plan, and the jobs history
// keeps the shared Activity capsule.
func (m *Mobile) sessionActionSheet(c *ui.Context) {
	m.mu.Lock()
	open := m.actionSheetOpen && m.menuFor == "session"
	m.mu.Unlock()
	if !open {
		return
	}
	server, proj, ok := m.activeSession()
	if !ok {
		return
	}
	sessionID := string(proj.Session.ID)
	title := m.sessionTitle(c, &proj)
	actions := []clientui.MobileAction{
		{Label: msg(c, "mobile.session.fork", nil), OnTap: func() { m.forkSession(sessionID) }},
		{Label: msg(c, "mobile.session.export", nil), OnTap: func() { m.exportSession(sessionID) }},
	}
	if staged := proj.Revert != nil; staged {
		actions = append(actions,
			clientui.MobileAction{Label: msg(c, "panel.commitRevert", nil),
				OnTap: func() { m.commitRevert(sessionID, string(proj.Revert.SnapshotID)) }},
			clientui.MobileAction{Label: msg(c, "panel.cancelRevert", nil),
				OnTap: func() { m.clearRevert(sessionID) }},
		)
	}
	actions = append(actions,
		clientui.MobileAction{Label: msg(c, "mobile.session.copyIDs", nil),
			OnTap: func() { m.copyIDs(c, server, &proj) }},
		clientui.MobileAction{
			Label:       msg(c, "mobile.session.delete", nil),
			Destructive: true,
			OnTap: func() {
				m.menuFor = ""
				m.deleteSessionID = sessionID
			},
		},
	)
	clientui.MobileActionSheet(c, &m.actionSheetOpen, clientui.MobileActionSheetOptions{Title: title}, actions...)
	if !m.actionSheetOpen && m.menuFor == "session" {
		// The sheet went away by a tap outside or back: the menu closes
		// with it.
		m.menuFor = ""
	}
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

// forkSession forks the open session and opens the fork.
func (m *Mobile) forkSession(sessionID string) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		forked, err := server.Connection().ForkSession(context.Background(), clientcore.ParseID(sessionID))
		if err != nil {
			logf("fork the session: %v", err)
			return
		}
		workspace := string(forked.WorkspaceID)
		id := string(forked.ID)
		m.onMain(func() {
			m.popRoute()
			m.selectSession(workspace, id)
		})
	}()
}

// exportSession exports the open session's tree and hands the archive to the
// platform's share.
func (m *Mobile) exportSession(sessionID string) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		data, filename, err := server.Connection().ExportSession(context.Background(),
			clientcore.ParseID(sessionID), true)
		if err != nil {
			logf("export the session: %v", err)
			return
		}
		m.onMain(func() { m.deliverExport(sessionID, filename, data) })
	}()
}

// deliverExport hands one exported archive to the injected deliverer, or to
// the system's share sheet through a temporary file.
func (m *Mobile) deliverExport(sessionID, filename string, data []byte) {
	if m.cfg.ExportArchive != nil {
		m.cfg.ExportArchive(sessionID, filename, data)
		return
	}
	file, err := os.CreateTemp("", filename)
	if err != nil {
		logf("stage the export: %v", err)
		return
	}
	path := file.Name()
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		logf("write the export: %v", err)
		return
	}
	if err := file.Close(); err != nil {
		logf("write the export: %v", err)
		return
	}
	if err := mygo.Share(mygo.ShareOptions{Files: []string{path}}); err != nil {
		logf("share the export: %v", err)
	}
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

// copyIDs puts the session and workspace IDs on the clipboard.
func (m *Mobile) copyIDs(c *ui.Context, server *clientcore.ServerCore, proj *clientcore.SessionProjection) {
	text := "session " + string(proj.Session.ID) +
		"\nworkspace " + string(proj.Session.WorkspaceID)
	c.WriteClipboard(text)
}
