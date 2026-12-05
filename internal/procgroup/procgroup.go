// Package procgroup gives every child process Artemis starts — shell runs,
// jobs, and PTYs — the same process-group lifecycle: a fresh group so a
// cancellation reaches grandchildren, and the documented SIGTERM, two-second
// grace, then SIGKILL sequence.
package procgroup

import (
	"errors"
	"os/exec"
	"time"
)

// KillGrace is the documented wait between SIGTERM and SIGKILL.
const KillGrace = 2 * time.Second

// DrainGrace is how long a finished child's output pipe may stay open for a
// grandchild that inherited it before the reader is cut loose.
const DrainGrace = 500 * time.Millisecond

// ExitStatus maps a wait error to the exit code or terminating signal. A nil
// error is exit code 0.
func ExitStatus(waitErr error) (*int, string) {
	if waitErr == nil {
		code := 0
		return &code, ""
	}
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) || exitErr.ProcessState == nil {
		return nil, ""
	}
	if name, ok := SignalName(exitErr.ProcessState); ok {
		return nil, name
	}
	code := exitErr.ExitCode()
	if code < 0 {
		return nil, ""
	}
	return &code, ""
}
