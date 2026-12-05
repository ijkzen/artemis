//go:build windows

package pathjail_test

import (
	"errors"
	"testing"

	"github.com/ijkzen/artemis/internal/pathjail"
)

// TestResolveRejectsWindowsReservedNames covers the WS-1 names Windows cannot
// address as ordinary local files.
func TestResolveRejectsWindowsReservedNames(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	names := []string{
		"CON", "con.txt", "aux", "NUL", "PRN", "COM1", "LPT9",
		"file.txt:stream",
		"trailing.",
		"trailing ",
		`C:drive-relative`,
		`\\server\share\file`,
	}
	for _, name := range names {
		if _, err := jail.Resolve(name); !errors.Is(err, pathjail.ErrNotLocal) {
			t.Errorf("Resolve(%q) error = %v, want ErrNotLocal", name, err)
		}
	}

	// A drive-absolute path is a legal external path: the volume component
	// must not be mistaken for an alternate data stream.
	if _, err := jail.Resolve(`C:\Windows\notepad.exe`); errors.Is(err, pathjail.ErrNotLocal) {
		t.Errorf("Resolve(drive-absolute) rejected with ErrNotLocal: %v", err)
	}
}
