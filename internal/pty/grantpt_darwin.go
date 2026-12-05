//go:build darwin

package pty

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// grantPTY grants and unlocks a Darwin master and returns the slave path.
func grantPTY(master *os.File) (string, error) {
	fd := int(master.Fd())
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCPTYGRANT, 0); err != nil {
		return "", fmt.Errorf("pty: grantpt: %w", err)
	}
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCPTYUNLK, 0); err != nil {
		return "", fmt.Errorf("pty: unlockpt: %w", err)
	}
	var name [128]byte
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd),
		uintptr(unix.TIOCPTYGNAME), uintptr(unsafe.Pointer(&name[0])))
	if errno != 0 {
		return "", fmt.Errorf("pty: ptsname: %w", errno)
	}
	for i, b := range name {
		if b == 0 {
			return string(name[:i]), nil
		}
	}
	return string(name[:]), nil
}
