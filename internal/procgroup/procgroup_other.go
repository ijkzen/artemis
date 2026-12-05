//go:build !unix

package procgroup

import (
	"os"
	"os/exec"
	"time"
)

// Configure is a no-op on platforms without Unix process groups.
func Configure(*exec.Cmd) {}

// Kill terminates the process. Windows job objects land with a later ticket.
func Kill(command *exec.Cmd, _ time.Duration) {
	if command != nil && command.Process != nil {
		_ = command.Process.Kill()
	}
}

// SignalName is unavailable without wait statuses.
func SignalName(*os.ProcessState) (string, bool) { return "", false }
