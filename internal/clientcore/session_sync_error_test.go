package clientcore_test

import (
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// TestSessionSyncErrorReportsFailedFirstSyncAndClearsOnRetry protects the
// distinction between "still syncing" and "initial sync ended in failure":
// when a focused session's first sync gets a terminal 404 before any
// projection exists, SessionSyncError reports the reason instead of dropping
// it silently, and a focus re-assertion clears the error and can sync once the
// server serves the session again.
func TestSessionSyncErrorReportsFailedFirstSyncAndClearsOnRetry(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	core, server := newCore(t, fake, nil)
	missing := protocol.ID("ses_01missinginitial000000000001")

	mustFocusAndConnect(t, server, missing)
	// mustFocusAndConnect reaches live; the 404 initial sync ends its watcher
	// during the attempt, so the error may already be set or arrive a tick later.
	_ = core
	deadline := time.Now().Add(10 * time.Second)
	for server.SessionSyncError(missing) == nil {
		if _, ok := server.Session(missing); ok {
			t.Fatal("a session that returned 404 on sync has a projection")
		}
		if time.Now().After(deadline) {
			t.Fatal("initial sync 404 was not surfaced through SessionSyncError")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if state := server.State(); state != clientkit.StateLive {
		t.Fatalf("connection state = %s, want live despite one unknown session", state)
	}

	// Script the session now and re-assert focus (the Retry path): the error
	// clears synchronously and the new watch syncs a fresh projection.
	fake.setSync(missing, emptySync(missing))
	if err := server.SetFocus(clientcore.IDs(missing)); err != nil {
		t.Fatalf("SetFocus retry: %v", err)
	}
	if err := server.SessionSyncError(missing); err != nil {
		t.Fatalf("SessionSyncError after SetFocus = %v, want cleared", err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for {
		if _, ok := server.Session(missing); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the retried session never synced its projection")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := server.SessionSyncError(missing); err != nil {
		t.Fatalf("SessionSyncError after successful sync = %v, want nil", err)
	}
}
