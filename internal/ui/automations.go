package ui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The scheduled-task page in the main content area: the sidebar stays in
// place while the right column shows the shared list/create/edit page.

func (d *Desktop) automationController() *clientui.AutomationsController {
	return d.automations
}

// openAutomations shows the scheduled-task page for the active server.
func (d *Desktop) openAutomations() {
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	d.mu.Lock()
	d.automationsOpen = true
	d.mu.Unlock()
	d.automations.Open(server)
}

// closeAutomationsView returns the main area to the conversation view.
func (d *Desktop) closeAutomationsView() {
	d.mu.Lock()
	d.automationsOpen = false
	d.mu.Unlock()
}

// openAutomationSession jumps from a run's history to its session.
func (d *Desktop) openAutomationSession(sessionID, _ string) {
	d.closeAutomationsView()
	d.selectSession(sessionID)
}

// automationDefaultWorkspace picks the workspace a new task starts in: the
// open draft or session's, else the server's first project.
func (d *Desktop) automationDefaultWorkspace(server *clientcore.ServerCore) string {
	if d.draftWorkspace != "" {
		return d.draftWorkspace
	}
	if _, proj, ok := d.activeSession(); ok {
		return string(proj.Session.WorkspaceID)
	}
	workspaces := server.Workspaces()
	if len(workspaces) > 0 {
		return string(workspaces[0].ID)
	}
	return ""
}

// automationsPageContent builds the scheduled-task page as the content
// column of the shell.
func (d *Desktop) automationsPageContent(c *ui.Context, sidebarNow float32) {
	column := ui.Column(c.Key("automations-content")).Grow(1).FillHeight()
	column.Children(func() {
		server, _, ok := d.activeServer()
		if !ok {
			ui.Row(c).Grow(1).Center().Children(func() {
				ui.Text(c, msg(c, "shell.noServer", nil)).TextColor(c.Theme().TextMuted)
			})
			return
		}
		ctrl := d.automationController()
		ctrl.SetServer(server)
		winW, _ := c.Size()
		clientui.AutomationsPage(c, ctrl, clientui.AutomationsPageOptions{
			Width:            winW - sidebarNow,
			DefaultWorkspace: d.automationDefaultWorkspace(server),
		})
	})
}
