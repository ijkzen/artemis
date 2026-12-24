//go:build !darwin

package ui

import "runtime"

// terminalPanelRadius is ZCode's workspacePanelRadiusPx off macOS: Windows
// uses 6 and Linux 12 (resolveWorkspaceShellPanelRadiusPx in
// app-shell/workspaceShellWindowChrome.ts).
func terminalPanelRadius() float32 {
	if runtime.GOOS == "windows" {
		return 6
	}
	return 12
}
