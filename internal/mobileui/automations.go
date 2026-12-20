package mobileui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The mobile shell's scheduled-task tab: the shared clientui page in a
// comfortable density as its own bottom destination, beside Sessions and
// Settings.

func (m *Mobile) automationController() *clientui.AutomationsController {
	return m.automations
}

// openAutomationSession jumps from a run's history to its session on the
// Sessions tab.
func (m *Mobile) openAutomationSession(sessionID, workspaceID string) {
	workspace := workspaceID
	if workspace == "" {
		workspace = string(m.topRoute().workspace)
	}
	m.selectSession(workspace, sessionID)
}

// automationsTabView builds the scheduled-task page as its own bottom tab,
// defaulting to the stack's current workspace or the server's first.
func (m *Mobile) automationsTabView(c *ui.Context) {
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
			BackLabel:        msg(c, "common.back", nil),
		})
	})
}
