package ui

import (
	"github.com/ijkzen/artemis/internal/clientcore"
)

// settingsWorkspaceString is the workspace the data pages read, as the
// connection's methods take it.
func (d *Desktop) settingsWorkspaceString(server *clientcore.ServerCore) (string, bool) {
	workspace, ok := d.settingsWorkspace(server)
	if !ok {
		return "", false
	}
	return string(workspace), true
}

// settingsWorkspace returns the workspace the data pages read: the open
// session's, or the server's first one.
func (d *Desktop) settingsWorkspace(server *clientcore.ServerCore) (clientcore.ID, bool) {
	if _, proj, ok := d.activeSession(); ok && string(proj.Session.WorkspaceID) != "" {
		return proj.Session.WorkspaceID, true
	}
	workspaces := server.Workspaces()
	if len(workspaces) == 0 {
		return "", false
	}
	return workspaces[0].ID, true
}
