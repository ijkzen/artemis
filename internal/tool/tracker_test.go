package tool

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// fakeFileInfo is a minimal os.FileInfo for tracker identity tests.
type fakeFileInfo struct {
	size  int64
	modNs time.Time
}

func (f fakeFileInfo) Name() string       { return "file" }
func (f fakeFileInfo) Size() int64        { return f.size }
func (f fakeFileInfo) Mode() os.FileMode  { return 0 }
func (f fakeFileInfo) ModTime() time.Time { return f.modNs }
func (f fakeFileInfo) IsDir() bool        { return false }
func (f fakeFileInfo) Sys() any           { return nil }

func TestTrackerRecordAndLookupArePerSession(t *testing.T) {
	t.Parallel()
	// Invariant: a recorded file identity is visible only to the session that
	// recorded it, so one session's read never authorizes another's write.
	tracker := NewTracker()
	mod := time.Unix(100, 0)
	tracker.Record("ses_a", "/ws/file", fakeFileInfo{size: 12, modNs: mod})
	tracker.Record("ses_b", "/ws/other", fakeFileInfo{size: 7, modNs: mod})

	identity, ok := tracker.Lookup("ses_a", "/ws/file")
	if !ok {
		t.Fatal("ses_a lost its recorded file")
	}
	if identity.Size != 12 || identity.ModNs != mod.UnixNano() {
		t.Fatalf("identity = %+v, want size 12 and the recorded mtime", identity)
	}
	if _, ok := tracker.Lookup("ses_b", "/ws/file"); ok {
		t.Fatal("ses_b sees ses_a's recorded file")
	}
	if _, ok := tracker.Lookup("ses_a", "/ws/other"); ok {
		t.Fatal("ses_a sees ses_b's recorded file")
	}
}

func TestTrackerDeleteSessionOnlyRemovesTargetSession(t *testing.T) {
	t.Parallel()
	// Invariant: deleting a session drops exactly its own records; another
	// session's read-before-write state survives.
	tracker := NewTracker()
	info := fakeFileInfo{size: 1, modNs: time.Unix(1, 0)}
	tracker.Record("ses_a", "/ws/file", info)
	tracker.Record("ses_b", "/ws/file", info)

	tracker.DeleteSession("ses_a")
	if _, ok := tracker.Lookup("ses_a", "/ws/file"); ok {
		t.Fatal("deleted session still has a tracked file")
	}
	if _, ok := tracker.Lookup("ses_b", "/ws/file"); !ok {
		t.Fatal("deleting ses_a cleared ses_b's tracked file")
	}

	tracker.DeleteSessions([]string{"ses_b", "ses_missing"})
	if _, ok := tracker.Lookup("ses_b", "/ws/file"); ok {
		t.Fatal("DeleteSessions did not clear ses_b")
	}
}

func TestTrackerDeleteSessionNilReceiverIsSafe(t *testing.T) {
	t.Parallel()
	// Invariant: cleanup callers may hold a nil tracker without a panic.
	var tracker *Tracker
	tracker.DeleteSession("ses_a")
	tracker.DeleteSessions([]string{"ses_a", "ses_b"})
	if _, ok := tracker.Lookup("ses_a", "/ws/file"); ok {
		t.Fatal("nil tracker reported a lookup hit")
	}
}

func TestTrackerCapClearsSessionFailsClosed(t *testing.T) {
	t.Parallel()
	// Invariant: at the cap a new path resets the session's map instead of
	// evicting one path. Dropped paths lookup false so write/edit asks for a
	// fresh read (read_before_write), never weakening the guard.
	tracker := NewTracker()
	info := fakeFileInfo{size: 1, modNs: time.Unix(1, 0)}
	for i := 0; i < maxTrackedFilesPerSession; i++ {
		tracker.Record("ses_a", fmt.Sprintf("/ws/file-%d", i), info)
	}
	if _, ok := tracker.Lookup("ses_a", "/ws/file-0"); !ok {
		t.Fatal("first recorded path missing before the cap was exceeded")
	}
	if got := len(tracker.sessions["ses_a"]); got != maxTrackedFilesPerSession {
		t.Fatalf("tracked files = %d, want %d", got, maxTrackedFilesPerSession)
	}

	tracker.Record("ses_a", "/ws/one-more", info)
	if _, ok := tracker.Lookup("ses_a", "/ws/file-0"); ok {
		t.Fatal("earlier path still lookup-true after the session cap reset")
	}
	if _, ok := tracker.Lookup("ses_a", "/ws/file-1"); ok {
		t.Fatal("second earlier path still lookup-true after the session cap reset")
	}
	if _, ok := tracker.Lookup("ses_a", "/ws/one-more"); !ok {
		t.Fatal("the new path that triggered the reset was not recorded")
	}
	if got := len(tracker.sessions["ses_a"]); got != 1 {
		t.Fatalf("tracked files after reset = %d, want 1", got)
	}
}

func TestTrackerUpdatingKnownPathAtCapKeepsOthers(t *testing.T) {
	t.Parallel()
	// Invariant: re-recording a path already in the session's map does not
	// count against the cap and never clears other entries.
	tracker := NewTracker()
	info := fakeFileInfo{size: 1, modNs: time.Unix(1, 0)}
	for i := 0; i < maxTrackedFilesPerSession; i++ {
		tracker.Record("ses_a", fmt.Sprintf("/ws/file-%d", i), info)
	}
	updated := fakeFileInfo{size: 99, modNs: time.Unix(2, 0)}
	tracker.Record("ses_a", "/ws/file-0", updated)

	if got := len(tracker.sessions["ses_a"]); got != maxTrackedFilesPerSession {
		t.Fatalf("tracked files = %d, want %d after updating a known path", got, maxTrackedFilesPerSession)
	}
	identity, ok := tracker.Lookup("ses_a", "/ws/file-0")
	if !ok || identity.Size != 99 {
		t.Fatalf("updated identity = %+v ok=%v, want size 99", identity, ok)
	}
	if _, ok := tracker.Lookup("ses_a", "/ws/file-1"); !ok {
		t.Fatal("updating a known path at the cap cleared another tracked file")
	}
}
