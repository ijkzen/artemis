//go:build e2e

package e2e_test

import (
	"testing"
	"time"
)

// unreadAtOf reads one session's unread marker straight from the daemon.
// Zero means read.
func unreadAtOf(f *appFixture, sessionID string) int64 {
	f.t.Helper()
	var list struct {
		Items []struct {
			ID       string `json:"id"`
			UnreadAt int64  `json:"unreadAt"`
		} `json:"items"`
	}
	if err := f.api.do("GET", "/api/v1/sessions", nil, &list); err != nil {
		f.t.Fatalf("read sessions: %v", err)
	}
	for _, item := range list.Items {
		if item.ID == sessionID {
			return item.UnreadAt
		}
	}
	f.t.Fatalf("session %s vanished from the listing", sessionID)
	return 0
}

// waitUnread polls the daemon until the session's unread marker matches
// want, naming the marker it saw when the deadline passes.
func waitUnread(f *appFixture, sessionID string, want bool, timeout time.Duration) {
	f.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		at := unreadAtOf(f, sessionID)
		if (at > 0) == want {
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("session %s unreadAt=%d, want unread=%v", sessionID, at, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestSessionUnreadMarksAndClearsThroughTheShell drives the real window
// over the real daemon: a completion outside the session the shell has
// open turns the row unread, the focused session's completion never does,
// and opening the unread session clears its marker.
func TestSessionUnreadMarksAndClearsThroughTheShell(t *testing.T) {
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Match: "watched prompt", Text: []string{"watched done."}},
			{Match: "background prompt", Text: []string{"background done."}},
		},
		workspaceFiles:    map[string]string{"main.go": "package main\n"},
		registerWorkspace: true,
	})
	watched := f.api.createSession(f.workspaceID, "Watched session")
	background := f.api.createSession(f.workspaceID, "Background session")

	// Open the watched session: from here on it is the one the user sees.
	row := f.waitTree(15*time.Second, "the watched row", func(s *treeSnapshot) bool {
		return s.byLabel("Session Watched session") != nil
	}).byLabel("Session Watched session")
	f.clickNode(row)
	f.waitTree(10*time.Second, "the watched session's composer", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byRolePrefix("textField", composerInputPrefix) != nil
	})

	// The focused session completes: no unread marker may appear on it.
	f.api.prompt(watched, "watched prompt")
	if !f.stub.waitCompletions(1, 30*time.Second) {
		t.Fatal("the watched completion never ran")
	}
	f.waitTree(20*time.Second, "the watched session to go idle", func(s *treeSnapshot) bool {
		return s.byLabel("Session Watched session") != nil && !f.client.tree(f.winID).hasText("Running ·")
	})

	// The unwatched session completes: its row goes unread, and the side
	// bar carries the marker.
	f.api.prompt(background, "background prompt")
	if !f.stub.waitCompletions(2, 30*time.Second) {
		t.Fatal("the background completion never ran")
	}
	waitUnread(f, background, true, 30*time.Second)
	// The writer already saw both terminal events, so the focused session
	// staying read is now a meaningful assertion.
	waitUnread(f, watched, false, 5*time.Second)

	// The unread dot rides the background row: the window folds the slot's
	// marker into the row button's label ("Unread <title>"), while the
	// watched row keeps its plain label.
	f.waitTree(10*time.Second, "the unread marker on the background row", func(s *treeSnapshot) bool {
		return s.byLabel("Unread Background session") != nil &&
			s.byLabel("Session Watched session") != nil
	})

	// Opening the unread session reads it: the marker clears both on the
	// daemon and off the row.
	bgRow := f.waitTree(10*time.Second, "the background row", func(s *treeSnapshot) bool {
		return s.byLabel("Session Background session") != nil
	}).byLabel("Session Background session")
	f.clickNode(bgRow)
	waitUnread(f, background, false, 15*time.Second)
	f.waitTree(5*time.Second, "the marker to clear off the row", func(s *treeSnapshot) bool {
		return s.byLabel("Session Background session") != nil &&
			s.byLabel("Unread Background session") == nil
	})
}
