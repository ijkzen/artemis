package clientcore_test

import (
	"testing"
	"time"

	"github.com/ijkzen/artemis/protocol"
)

// rootSummary is a root session's summary row: no parent, so it is a row the
// unread writer may mark.
func rootSummary() protocol.Session {
	return protocol.Session{ID: testSession, WorkspaceID: testWorkspace}
}

// childSummary is a subagent child's summary row: never its own unread row.
func childSummary() protocol.Session {
	session := rootSummary()
	session.ParentID = protocol.NewOptID(testWorkspace)
	return session
}

// awaitPostHits polls until the fake has recorded a POST count at a path
// suffix, or fails after a generous deadline.
func awaitPostHits(t *testing.T, fake *fakeServer, suffix string, want int) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := fake.postHits(suffix); got >= want {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	return fake.postHits(suffix)
}

// TestTerminalExecutionMarksAnUnwatchedSessionUnread protects the writer
// half: an execution that finished outside the focused set turns into an
// unread marker carrying the terminal event's time.
func TestTerminalExecutionMarksAnUnwatchedSessionUnread(t *testing.T) {
	t.Parallel()
	fake := newFakeServer()
	fake.setSummaries([]protocol.Session{rootSummary()})
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server)

	envelope := durableEvent(protocol.EventExecutionSucceeded, &protocol.ExecutionSucceededData{},
		testSession, 1, protocol.EventVersion1)
	envelope.Created = 5_000
	fake.publishBoth(testSession, envelope)

	if got := awaitPostHits(t, fake, "/unread", 1); got < 1 {
		t.Fatalf("the terminal execution posted %d unread marks, want one", got)
	}
	if body := fake.lastPost("/unread"); body != `{"at":5000}` {
		t.Fatalf("unread body = %s, want the terminal event's time", body)
	}
}

// TestFailedExecutionMarksAnUnwatchedSessionUnread protects the failure
// branch: a failed execution is a completion the user did not see.
func TestFailedExecutionMarksAnUnwatchedSessionUnread(t *testing.T) {
	t.Parallel()
	fake := newFakeServer()
	fake.setSummaries([]protocol.Session{rootSummary()})
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server)

	envelope := durableEvent(protocol.EventExecutionFailed, &protocol.ExecutionFailedData{Message: "boom"},
		testSession, 1, protocol.EventVersion1)
	fake.publishBoth(testSession, envelope)

	if got := awaitPostHits(t, fake, "/unread", 1); got < 1 {
		t.Fatalf("the failed execution posted %d unread marks, want one", got)
	}
}

// TestFocusedAndChildExecutionsNeverMarkUnread protects the writer's two
// refusals: the session the user has open never marks, and a subagent child
// ends without its own unread row.
func TestFocusedAndChildExecutionsNeverMarkUnread(t *testing.T) {
	t.Parallel()
	fake := newFakeServer()
	fake.setSummaries([]protocol.Session{rootSummary(), childSummary()})
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, testSession)

	envelope := durableEvent(protocol.EventExecutionSucceeded, &protocol.ExecutionSucceededData{},
		testSession, 1, protocol.EventVersion1)
	fake.publishBoth(testSession, envelope)
	child := durableEvent(protocol.EventExecutionSucceeded, &protocol.ExecutionSucceededData{},
		testSession2, 1, protocol.EventVersion1)
	fake.publishBoth(testSession2, child)

	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if fake.postHits("/unread") != 0 {
			t.Fatalf("the focused or child execution posted an unread mark: %s", fake.lastPost("/unread"))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestInterruptedExecutionNeverMarksUnread protects the user's own stop: an
// interrupted execution is no completion to read.
func TestInterruptedExecutionNeverMarksUnread(t *testing.T) {
	t.Parallel()
	fake := newFakeServer()
	fake.setSummaries([]protocol.Session{rootSummary()})
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server)

	envelope := durableEvent(protocol.EventExecutionInterrupted, &protocol.ExecutionInterruptedData{},
		testSession, 1, protocol.EventVersion1)
	fake.publishBoth(testSession, envelope)

	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if fake.postHits("/unread") != 0 {
			t.Fatalf("the interrupted execution posted an unread mark: %s", fake.lastPost("/unread"))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestUnreadBroadcastFoldsIntoSummaries protects the reader half: a transient
// session.unread.changed event lands on the summary row and the focused
// projection, and a focused session answers a marker with its own read.
func TestUnreadBroadcastFoldsIntoSummaries(t *testing.T) {
	t.Parallel()
	fake := newFakeServer()
	fake.setSummaries([]protocol.Session{rootSummary()})
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server)

	changed := controlEvent(protocol.EventSessionUnreadChanged,
		&protocol.SessionUnreadChangedData{UnreadAt: 5_000}, testSession)
	fake.publish(changed)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		summaries := server.Summaries()
		if len(summaries) == 1 && summaries[0].UnreadAt.Set && summaries[0].UnreadAt.Value == 5_000 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	summaries := server.Summaries()
	if len(summaries) != 1 || !summaries[0].UnreadAt.Set || summaries[0].UnreadAt.Value != 5_000 {
		t.Fatalf("summaries = %+v, want the marker folded in", summaries)
	}

	// The user is not watching this session (no focus), so no read follows:
	// the marker stays the server's truth until a shell opens the session.
	time.Sleep(100 * time.Millisecond)
	if fake.postHits("/read") != 0 {
		t.Fatalf("an unwatched session answered its own marker with a read: %s", fake.lastPost("/read"))
	}

	// A watcher answers: focusing the session and re-broadcasting the marker
	// makes this client clear it, the opposition a watching shell owes.
	if err := server.SetFocus([]protocol.ID{testSession}); err != nil {
		t.Fatalf("SetFocus: %v", err)
	}
	fake.publish(changed)
	awaitPostHits(t, fake, "/read", 1)
	if body := fake.lastPost("/read"); body != `{"expectedUnreadAt":5000}` {
		t.Fatalf("read body = %s, want the compare-and-clear marker", body)
	}
}

// TestFailedExecutionKeepsTheRowFailed protects the client's failed
// marker: a failed execution leaves the session failed — the summary row
// unfocused and the focused projection alike — until the next run opens,
// while a succeeded one goes back to idle.
func TestFailedExecutionKeepsTheRowFailed(t *testing.T) {
	t.Parallel()
	fake := newFakeServer()
	fake.setSummaries([]protocol.Session{rootSummary()})
	// The focus switch below re-syncs the session, so the fake serves the
	// sync read the real connection would make. Sequence 1 failed before
	// focus, so the snapshot sits at watermark 1 and failed — the ledger
	// stream attached after it expects sequence 2 next, never a gap back
	// from watermark 0.
	sync := emptySync(protocol.ID(testSession))
	sync.Watermark = 1
	sync.Session.Status = protocol.SessionStatusFailed
	fake.setSync(protocol.ID(testSession), sync)
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server)

	envelope := durableEvent(protocol.EventExecutionFailed, &protocol.ExecutionFailedData{Message: "boom"},
		testSession, 1, protocol.EventVersion1)
	fake.publishBoth(testSession, envelope)
	awaitSummaries := func() []protocol.Session {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if summaries := server.Summaries(); len(summaries) == 1 && summaries[0].Status == protocol.SessionStatusFailed {
				return summaries
			}
			time.Sleep(5 * time.Millisecond)
		}
		return server.Summaries()
	}
	if summaries := awaitSummaries(); len(summaries) != 1 || summaries[0].Status != protocol.SessionStatusFailed {
		t.Fatalf("unfocused summaries = %+v, want failed", summaries)
	}

	// Focused on, the same fact lands in the projection: the failed
	// execution keeps its row failed, and the next started one clears it.
	if err := server.SetFocus([]protocol.ID{testSession}); err != nil {
		t.Fatalf("SetFocus: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := server.Session(testSession); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the focused projection never appeared")
		}
		time.Sleep(5 * time.Millisecond)
	}
	envelope = durableEvent(protocol.EventExecutionFailed, &protocol.ExecutionFailedData{Message: "boom again"},
		testSession, 2, protocol.EventVersion1)
	fake.publishBoth(testSession, envelope)
	deadline = time.Now().Add(2 * time.Second)
	for {
		projection, ok := server.Session(testSession)
		if ok && projection.Session.Status == protocol.SessionStatusFailed && projection.Watermark >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("focused projection = %+v, want failed", projection)
		}
		time.Sleep(5 * time.Millisecond)
	}
	envelope = durableEvent(protocol.EventExecutionStarted, &protocol.ExecutionStartedData{},
		testSession, 3, protocol.EventVersion1)
	fake.publishBoth(testSession, envelope)
	deadline = time.Now().Add(2 * time.Second)
	for {
		projection, ok := server.Session(testSession)
		if ok && projection.Session.Status == protocol.SessionStatusBusy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("projection after the next run = %+v, want busy", projection)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestMarkSessionReadSendsTheKnownMarker protects the shell-facing clear: the
// expected marker is the summary's own marker, so a clear that races a newer
// signal stays a no-op on the server.
func TestMarkSessionReadSendsTheKnownMarker(t *testing.T) {
	t.Parallel()
	fake := newFakeServer()
	fake.setSummaries([]protocol.Session{rootSummary()})
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server)

	fake.publish(controlEvent(protocol.EventSessionUnreadChanged,
		&protocol.SessionUnreadChangedData{UnreadAt: 5_000}, testSession))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if summaries := server.Summaries(); len(summaries) == 1 && summaries[0].UnreadAt.Set {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	server.MarkSessionRead(testSession)
	awaitPostHits(t, fake, "/read", 1)
	if body := fake.lastPost("/read"); body != `{"expectedUnreadAt":5000}` {
		t.Fatalf("read body = %s, want the summary's own marker", body)
	}
}
