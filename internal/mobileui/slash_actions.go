package mobileui

import (
	"context"
	"errors"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// slashActions lists the client-local slash commands the composer appends to
// the Commands section: /plan and /build switch the session's (or draft's)
// agent (sticky until switched back, matching OpenCode), plus /compact on an
// idle open session and /reload while a workspace is focused.
func (m *Mobile) slashActions() []SlashCommand {
	actions := []SlashCommand{
		{
			ID:          "plan",
			Title:       "plan",
			Description: msgNow("composer.slash.action.plan.description", nil),
			Run:         func() { m.applyAgent("plan") },
		},
		{
			ID:          "build",
			Title:       "build",
			Description: msgNow("composer.slash.action.build.description", nil),
			Run:         func() { m.applyAgent("build") },
		},
	}
	if _, proj, ok := m.activeSession(); ok && (proj.Execution == nil || string(proj.Execution.Status) != "running") {
		actions = append(actions, SlashCommand{
			ID:          "compact",
			Title:       "compact",
			Description: msgNow("composer.slash.action.compact.description", nil),
			Run:         m.compactActiveSession,
		})
	}
	if workspace := m.composerWorkspace(); workspace != "" {
		actions = append(actions, SlashCommand{
			ID:          "reload",
			Title:       "reload",
			Description: msgNow("composer.slash.action.reload.description", nil),
			Run:         m.reloadComposerWorkspace,
		})
	}
	return actions
}

// composerWorkspace is the workspace the composer is scoped to: the open
// draft's, or the focused session's.
func (m *Mobile) composerWorkspace() string {
	if top, active := m.draftActive(); active {
		return string(top.workspace)
	}
	if _, proj, ok := m.activeSession(); ok {
		return string(proj.Session.WorkspaceID)
	}
	if top := m.topRoute(); top.kind == routeSessionPage {
		return string(top.workspace)
	}
	return ""
}

// compactActiveSession asks the server to compact the focused idle session.
// A second request while one is already in flight is refused locally with a
// notice instead of racing the server's compacting reservation.
func (m *Mobile) compactActiveSession() {
	server, session, ok := m.activeSession()
	if !ok {
		return
	}
	id := string(session.Session.ID)
	m.mu.Lock()
	if m.compacting[id] {
		m.mu.Unlock()
		m.composer.notice = "composer.slash.compacting"
		return
	}
	if m.compacting == nil {
		m.compacting = map[string]bool{}
	}
	m.compacting[id] = true
	m.mu.Unlock()
	go func() {
		_, err := server.Connection().CompactSession(context.Background(), session.Session.ID)
		m.onMain(func() {
			m.mu.Lock()
			delete(m.compacting, id)
			m.mu.Unlock()
			if err != nil {
				m.composer.notice = slashActionErrorKey(err, false)
			}
		})
	}()
}

// reloadComposerWorkspace forces the focused workspace's configuration to
// re-resolve and refresh its MCP connections.
func (m *Mobile) reloadComposerWorkspace() {
	workspace := m.composerWorkspace()
	server, _, ok := m.activeServer()
	if !ok || workspace == "" {
		return
	}
	go func() {
		_, err := server.Connection().ReloadConfig(context.Background(), clientcore.ParseID(workspace))
		m.onMain(func() {
			if err != nil {
				m.composer.notice = slashActionErrorKey(err, true)
				return
			}
			m.invalidateSlashCatalog(workspace)
			m.refreshConfigValues()
		})
	}()
}

// slashActionErrorKey maps a local slash action's failure to its localized
// notice key.
func slashActionErrorKey(err error, reload bool) string {
	if reload {
		return "composer.slash.reloadFailed"
	}
	var api *clientkit.APIError
	if errors.As(err, &api) {
		switch api.Code {
		case "busy":
			return "composer.slash.compactBusy"
		case "nothing_to_compact":
			return "composer.slash.compactNothing"
		}
	}
	return "composer.slash.compactFailed"
}
