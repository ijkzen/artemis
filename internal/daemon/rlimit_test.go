//go:build unix

package daemon

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestDisableCoreDumps(t *testing.T) {
	if err := disableCoreDumps(); err != nil {
		t.Fatalf("disableCoreDumps: %v", err)
	}
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_CORE, &limit); err != nil {
		t.Fatalf("Getrlimit: %v", err)
	}
	if limit.Cur != 0 || limit.Max != 0 {
		t.Errorf("RLIMIT_CORE = {Cur: %d, Max: %d}, want both 0", limit.Cur, limit.Max)
	}
}
