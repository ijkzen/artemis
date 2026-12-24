package state_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
)

// TestUnreadMarkerRoundTrip protects the unread marker's durable shape: a
// write lands on the listing and the session read, a second write never moves
// the marker backward, and a read clears it off both.
func TestUnreadMarkerRoundTrip(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "Unread round trip")

	marker, err := store.MarkSessionUnread(context.Background(), session.ID, 5_000)
	if err != nil {
		t.Fatalf("MarkSessionUnread: %v", err)
	}
	if marker != 5_000 {
		t.Fatalf("first marker = %d, want the given time", marker)
	}
	listed, _, err := store.ListSessions(context.Background(), workspace.ID, "", 10)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(listed) != 1 || listed[0].UnreadAt != 5_000 {
		t.Fatalf("the listing lost the marker: %+v", listed)
	}
	read, err := store.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if read.UnreadAt != 5_000 {
		t.Fatalf("GetSession unread = %d, want 5000", read.UnreadAt)
	}

	// A stale signal never pulls the marker backward.
	older, err := store.MarkSessionUnread(context.Background(), session.ID, 4_000)
	if err != nil {
		t.Fatalf("second MarkSessionUnread: %v", err)
	}
	if older <= marker {
		t.Fatalf("second marker = %d, want it to advance past %d", older, marker)
	}

	cleared, err := store.MarkSessionRead(context.Background(), session.ID, marker)
	if err != nil {
		t.Fatalf("MarkSessionRead: %v", err)
	}
	if cleared {
		t.Fatalf("a clear that races a newer marker cleared it anyway")
	}
	read, err = store.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if read.UnreadAt == 0 {
		t.Fatalf("the CAS clear erased a newer marker")
	}

	current := read.UnreadAt
	cleared, err = store.MarkSessionRead(context.Background(), session.ID, current)
	if err != nil {
		t.Fatalf("MarkSessionRead: %v", err)
	}
	if !cleared {
		t.Fatalf("the matching clear did not land")
	}
	read, err = store.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if read.UnreadAt != 0 {
		t.Fatalf("GetSession unread = %d, want 0 after the read", read.UnreadAt)
	}
	listed, _, err = store.ListSessions(context.Background(), workspace.ID, "", 10)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(listed) != 1 || listed[0].UnreadAt != 0 {
		t.Fatalf("the listing kept a cleared marker: %+v", listed)
	}
}

// TestUnreadMarkerClearsUnconditionallyWithoutAExpected protects the no-marker
// clear path a caller that has not seen the marker yet uses.
func TestUnreadMarkerClearsUnconditionallyWithoutAExpected(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "Unconditional clear")

	if _, err := store.MarkSessionUnread(context.Background(), session.ID, 7_000); err != nil {
		t.Fatalf("MarkSessionUnread: %v", err)
	}
	cleared, err := store.MarkSessionRead(context.Background(), session.ID, 0)
	if err != nil {
		t.Fatalf("MarkSessionRead: %v", err)
	}
	if !cleared {
		t.Fatalf("the unconditional clear did not land")
	}
	read, err := store.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if read.UnreadAt != 0 {
		t.Fatalf("unread = %d, want 0", read.UnreadAt)
	}
	cleared, err = store.MarkSessionRead(context.Background(), session.ID, 0)
	if err != nil {
		t.Fatalf("second MarkSessionRead: %v", err)
	}
	if cleared {
		t.Fatalf("clearing a read session reports a cleared marker")
	}
}

// TestUnreadMarkerDiesWithTheSession protects the cascade: a deleted session
// leaves no unread row behind, so the same ID can never resurrect a stale
// marker.
func TestUnreadMarkerDiesWithTheSession(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "Doomed")

	if _, err := store.MarkSessionUnread(context.Background(), session.ID, 9_000); err != nil {
		t.Fatalf("MarkSessionUnread: %v", err)
	}
	if err := store.DeleteSession(context.Background(), session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	listed, _, err := store.ListSessions(context.Background(), workspace.ID, "", 10)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(listed) != 0 {
		t.Fatalf("the deleted session survived the listing: %+v", listed)
	}
	if _, err := store.MarkSessionUnread(context.Background(), session.ID, 9_100); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("marking a deleted session = %v, want ErrNotFound", err)
	}
}

// TestUnreadWriteOnAMissingSessionIsNotFound protects the endpoint's 404: a
// marker write names an existing session or fails closed.
func TestUnreadWriteOnAMissingSessionIsNotFound(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	if _, err := store.MarkSessionRead(context.Background(), "ses_missing", 0); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("MarkSessionRead = %v, want ErrNotFound", err)
	}
}
