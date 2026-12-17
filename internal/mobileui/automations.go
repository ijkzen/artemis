package mobileui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The mobile shell's scheduled-task page: the shared clientui page in a
// comfortable density with its own route on the Sessions stack.

func (m *Mobile) automationController() *clientui.AutomationsController {
	return m.automations
}

// openAutomationsRoute pushes the scheduled-task page for a workspace.
func (m *Mobile) openAutomationsRoute(base route) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	if base.workspace == "" {
		if top := m.topRoute(); top.workspace != "" {
			base.workspace = top.workspace
		} else if workspaces := server.Workspaces(); len(workspaces) > 0 {
			base.workspace = workspaces[0].ID
		}
	}
	base.kind = routeAutomations
	m.automationController().Open(server)
	m.pushRoute(base)
}

// closeAutomationsRoute returns from the list to the page below it.
func (m *Mobile) closeAutomationsRoute() {
	if m.topRoute().kind == routeAutomations {
		m.popRoute()
	}
}

// openAutomationSession jumps from a run's history to its session.
func (m *Mobile) openAutomationSession(sessionID, workspaceID string) {
	if m.topRoute().kind == routeAutomations {
		m.popRoute()
	}
	workspace := workspaceID
	if workspace == "" {
		workspace = string(m.topRoute().workspace)
	}
	m.selectSession(workspace, sessionID)
}

// automationsView builds the scheduled-task page inside the active tab.
func (m *Mobile) automationsView(c *ui.Context) {
	t := c.Theme()
	top := m.topRoute()
	ui.Column(c.Key("mobile-automations")).Fill().Background(t.Background).Children(func() {
		server, _, ok := m.activeServer()
		if !ok {
			ui.Text(c, msg(c, "shell.noServer", nil)).TextColor(t.TextMuted).Padding(16)
			return
		}
		ctrl := m.automationController()
		ctrl.SetServer(server)
		width, _ := c.Size()
		defaultWorkspace := string(top.workspace)
		if defaultWorkspace == "" {
			if workspaces := server.Workspaces(); len(workspaces) > 0 {
				defaultWorkspace = string(workspaces[0].ID)
			}
		}
		clientui.AutomationsPage(c, ctrl, clientui.AutomationsPageOptions{
			Density:          clientui.DensityComfortable,
			Width:            width,
			DefaultWorkspace: defaultWorkspace,
			ShowListBack:     true,
			BackLabel:        msg(c, "common.back", nil),
		})
	})
}

var _ = clientcore.ID("")
