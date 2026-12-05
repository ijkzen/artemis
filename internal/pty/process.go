package pty

import (
	"os"
	"os/exec"
)

// process is one spawned PTY: the master side the server reads and writes,
// and the child command.
type process struct {
	master *os.File
	cmd    *exec.Cmd
}
