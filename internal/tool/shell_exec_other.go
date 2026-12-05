//go:build !unix

package tool

import (
	"os"
	"os/exec"
	"time"
)

// configureProcessGroup is a no-op on platforms without process groups.
func configureProcessGroup(*exec.Cmd) {}

// killProcessGroup terminates the process. A job object lands with the
// background-job ticket.
func killProcessGroup(command *exec.Cmd, _ time.Duration) {
	if command.Process != nil {
		_ = command.Process.Kill()
	}
}

// signalName is unavailable without wait statuses.
func signalName(*os.ProcessState) (string, bool) { return "", false }
