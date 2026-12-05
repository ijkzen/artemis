//go:build unix && !darwin && !linux

package pty

import "os"

// grantPTY reports that this Unix variant has no implemented PTY allocation.
func grantPTY(*os.File) (string, error) { return "", ErrUnsupported }
