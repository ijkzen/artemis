package ui

// clearPanel drops the panel's state: a server or session change carries
// nothing over.
func (d *Desktop) clearPanel() {
	d.mu.Lock()
	d.filesPanel = nil
	d.panelWorkspace = ""
	d.mu.Unlock()
}

func (d *Desktop) showWorkspaceFiles(workspace string) {
	d.openPaneFiles(workspace)
}
