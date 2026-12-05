//go:build !unix

package pty

import "os"

// spawn reports that this build cannot allocate a pseudo-terminal.
func spawn(StartRequest) (*process, error) { return nil, ErrUnsupported }

// setSize reports that this build has no PTY to resize.
func setSize(*os.File, int, int) error { return ErrUnsupported }
