package ui

// clearPanel drops the panel's state: a server or session change carries
// nothing over.
func (d *Desktop) clearPanel() {
	d.mu.Lock()
	d.filesPanel = nil
	d.panelWorkspace = ""
	d.panelFilesRoot = ""
	d.mu.Unlock()
}

func (d *Desktop) showWorkspaceFiles(workspace string) {
	d.mu.Lock()
	d.panelFilesRoot = ""
	d.mu.Unlock()
	d.openPaneFiles(workspace)
}

// showWorkspaceFilesInRoot opens the Files side panel rooted at one project
// directory root `root` (for a multi-directory project's View files per root).
func (d *Desktop) showWorkspaceFilesInRoot(workspace, root string) {
	d.mu.Lock()
	d.panelFilesRoot = root
	d.mu.Unlock()
	d.openPaneFiles(workspace)
}
