package protocol

// LooseWorkspaceID is the reserved ID of the server-managed workspace that
// holds loose tasks: sessions the user starts without binding them to a
// registered project workspace. The row exists in storage so the runtime can
// resolve configuration, permissions, and its dedicated working directory the
// same way it does for any workspace, but it is never listed as a project.
const LooseWorkspaceID = "ws_00000000-0000-7000-8000-000000000000"

// IsLooseWorkspace reports whether id names the loose-task workspace.
func IsLooseWorkspace(id string) bool {
	return id == LooseWorkspaceID
}
