package clientcore

import (
	"strings"
	"testing"
)

// TestSQLiteReadOnlyDSNNormalizesWindowsAndPOSIXPaths protects local source
// key reading on Windows: backslashes must become forward slashes and drive
// letters must carry a leading slash in file: URIs, never %5C escapes.
func TestSQLiteReadOnlyDSNNormalizesWindowsAndPOSIXPaths(t *testing.T) {
	t.Parallel()
	win := sqliteReadOnlyDSN(`C:\Users\alice\AppData\artemis\artemisd.db`)
	if !strings.Contains(win, "file:///C:/Users/alice/AppData/artemis/artemisd.db?") {
		t.Fatalf("Windows DSN path malformed: %s", win)
	}
	if strings.Contains(win, "%5C") || strings.Contains(win, `\`) {
		t.Fatalf("Windows DSN retained backslash escape: %s", win)
	}
	if !strings.Contains(win, "mode=ro") || !strings.Contains(win, "query_only") {
		t.Fatalf("read-only guards missing from DSN: %s", win)
	}

	posix := sqliteReadOnlyDSN("/Users/alice/Library/Application Support/artemis/artemisd.db")
	if !strings.HasPrefix(posix, "file:///Users/alice/Library/") || !strings.Contains(posix, "%20") {
		t.Fatalf("POSIX path with spaces not URI-encoded properly: %s", posix)
	}
}
