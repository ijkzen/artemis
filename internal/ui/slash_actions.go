package ui

import (
	"context"
	"errors"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// slashActions lists the client-local slash commands the composer appends to
// the Commands section: /plan and /build switch the session's (or draft's)
// agent — Plan stays active until /build or a new session switches back to
// Build, matching OpenCode's sticky agent switch — plus /compact on an idle
// open session and /reload while a workspace is focused. They are resolved
// per build so availability follows the focused session.
func (d *Desktop) slashActions() []SlashCommand {
	actions := []SlashCommand{
		{
			ID:          "plan",
			Title:       "plan",
			Description: msgNow("composer.slash.action.plan.description", nil),
			Run:         func() { d.applyAgent("plan") },
		},
		{
			ID:          "build",
			Title:       "build",
			Description: msgNow("composer.slash.action.build.description", nil),
			Run:         func() { d.applyAgent("build") },
		},
	}
	if _, proj, ok := d.activeSession(); ok && (proj.Execution == nil || string(proj.Execution.Status) != "running") {
		actions = append(actions, SlashCommand{
			ID:          "compact",
			Title:       "compact",
			Description: msgNow("composer.slash.action.compact.description", nil),
			Run:         d.compactActiveSession,
		})
	}
	if workspace := d.composerWorkspace(); workspace != "" {
		actions = append(actions, SlashCommand{
			ID:          "reload",
			Title:       "reload",
			Description: msgNow("composer.slash.action.reload.description", nil),
			Run:         d.reloadComposerWorkspace,
		})
	}
	return actions
}

// compactActiveSession asks the server to compact the focused idle session.
// A second request while one is already in flight is refused locally with a
// notice instead of racing the server's compacting reservation.
func (d *Desktop) compactActiveSession() {
	server, session, ok := d.activeSession()
	if !ok {
		return
	}
	id := string(session.Session.ID)
	d.mu.Lock()
	if d.compacting[id] {
		d.mu.Unlock()
		d.composer.notice = "composer.slash.compacting"
		return
	}
	if d.compacting == nil {
		d.compacting = map[string]bool{}
	}
	d.compacting[id] = true
	d.mu.Unlock()
	go func() {
		_, err := server.Connection().CompactSession(context.Background(), session.Session.ID)
		d.onMain(func() {
			d.mu.Lock()
			delete(d.compacting, id)
			d.mu.Unlock()
			if err != nil {
				d.composer.notice = slashActionErrorKey(err, false)
			}
		})
	}()
}

// reloadComposerWorkspace forces the focused workspace's configuration to
// re-resolve and refresh its MCP connections.
func (d *Desktop) reloadComposerWorkspace() {
	workspace := d.composerWorkspace()
	server, _, ok := d.activeServer()
	if !ok || workspace == "" {
		return
	}
	go func() {
		_, err := server.Connection().ReloadConfig(context.Background(), clientcore.ParseID(workspace))
		d.onMain(func() {
			if err != nil {
				d.composer.notice = slashActionErrorKey(err, true)
				return
			}
			d.invalidateSlashCatalog(workspace)
			d.refreshConfigValues()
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
