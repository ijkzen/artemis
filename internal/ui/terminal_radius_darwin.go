//go:build darwin

package ui

import (
	"strconv"
	"strings"
	"syscall"
)

// terminalPanelRadius is ZCode's workspacePanelRadiusPx on macOS: 12 on
// Tahoe 26+, and 6 on older macOS versions or when the product version
// cannot be read (resolveWorkspaceShellPanelRadiusPx in
// app-shell/workspaceShellWindowChrome.ts).
func terminalPanelRadius() float32 {
	major := 0
	if v, err := syscall.Sysctl("kern.osproductversion"); err == nil {
		major, _ = strconv.Atoi(strings.SplitN(v, ".", 2)[0])
	}
	if major >= 26 {
		return 12
	}
	return 6
}
