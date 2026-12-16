package server_test

import (
	"os/exec"
	"runtime"
	"testing"

	"github.com/ijkzen/artemis/internal/permission"
)

// requireAnalyzableShell skips a test that runs the shell tool where no
// shell with a scanner grammar is available: Windows without bash resolves
// cmd.exe, which the scanner refuses by design.
func requireAnalyzableShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if _, err := exec.LookPath("bash"); err != nil {
			t.Skip("no analyzable shell on this platform")
		}
	}
}

// shellAllowed permits every shell command, so a background call does not
// block on an approval the test is not about.
func shellAllowed() permission.Config {
	return permission.Config{Global: []permission.Rule{{
		Action: permission.ActionShell, Resource: "*", Effect: permission.Allow, Layer: permission.LayerGlobal,
	}}}
}

// shellAsks reverses the shipped shell allow for the approval-path tests,
// which exercise the ask plumbing rather than the default policy.
func shellAsks() permission.Config {
	return permission.Config{Global: []permission.Rule{{
		Action: permission.ActionShell, Resource: "*", Effect: permission.Ask, Layer: permission.LayerGlobal,
	}}}
}
