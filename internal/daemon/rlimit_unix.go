//go:build unix

package daemon

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// disableCoreDumps prevents a crash from writing process memory, which may
// contain provider credentials or the local token, to disk.
func disableCoreDumps() error {
	limit := &unix.Rlimit{Cur: 0, Max: 0}
	if err := unix.Setrlimit(unix.RLIMIT_CORE, limit); err != nil {
		return fmt.Errorf("daemon: disable core dumps: %w", err)
	}
	return nil
}
