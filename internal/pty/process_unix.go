//go:build unix

package pty

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// spawn allocates a pseudo-terminal, starts the shell on the slave side, and
// returns the master.
func spawn(req StartRequest) (*process, error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, fmt.Errorf("pty: open /dev/ptmx: %w", err)
	}
	name, err := grantPTY(master)
	if err != nil {
		_ = master.Close()
		return nil, err
	}
	slave, err := os.OpenFile(name, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("pty: open %s: %w", name, err)
	}
	defer func() { _ = slave.Close() }()
	if err := setSize(master, req.Cols, req.Rows); err != nil {
		_ = master.Close()
		return nil, err
	}

	command := exec.Command(req.ShellPath, req.ShellArgs...)
	command.Dir = req.Workdir
	command.Env = req.Env
	command.Stdin = slave
	command.Stdout = slave
	command.Stderr = slave
	// The child leads a new session and takes the slave as its controlling
	// terminal; fd 0 is the slave after os/exec's dup.
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := command.Start(); err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("pty: start %s: %w", req.ShellPath, err)
	}
	return &process{master: master, cmd: command}, nil
}

// setSize applies a terminal window size to the master.
func setSize(master *os.File, cols, rows int) error {
	err := unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{
		Row: uint16(rows),
		Col: uint16(cols),
	})
	if err != nil {
		return fmt.Errorf("pty: resize: %w", err)
	}
	return nil
}
