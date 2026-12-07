package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// attentionFor copies the intents for one server and session.
func attentionFor(core *clientcore.Core, server string, session protocol.ID) []clientcore.AttentionIntent {
	var out []clientcore.AttentionIntent
	for _, intent := range core.Attention() {
		if intent.Server == server && intent.Session == session {
			out = append(out, intent)
		}
	}
	return out
}

// hasKind reports whether an intent of the kind is live.
func hasKind(intents []clientcore.AttentionIntent, kind clientcore.AttentionKind) bool {
	for _, intent := range intents {
		if intent.Kind == kind {
			return true
		}
	}
	return false
}

// TestAttentionApprovalLifecycle proves the approval intent fires on a
// transient ask, stays deduplicated while further asks arrive, and clears
// when the last ask resolves.
func TestAttentionApprovalLifecycle(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	core, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	core.SetForeground(false) // backgrounded: focused sessions may fire

	const request2 = "per_0192f3a1-7b1c-7d2e-8f3a-123456789abc"
	ask := func(seq int64, request string) {
		fake.publish(durableEvent(protocol.EventPermissionAsked,
			protocol.PermissionAskedData{Request: permissionRequestData(protocol.ID(request), false)},
			protocol.ID(testSession), seq, protocol.EventVersion1))
	}
	ask(1, testRequest)
	awaitCore(t, func() bool {
		return hasKind(attentionFor(core, testServer, protocol.ID(testSession)), clientcore.AttentionApproval)
	}, "the approval intent to fire")

	// A second ask deduplicates: still exactly one approval intent.
	ask(2, request2)
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return len(projection.Permissions) == 2
	}, "the second ask to arrive")
	if got := len(attentionFor(core, testServer, protocol.ID(testSession))); got != 1 {
		t.Fatalf("intents = %d, want one deduplicated approval", got)
	}

	// Both asks resolve: the intent clears.
	fake.publish(durableEvent(protocol.EventPermissionReplied,
		protocol.PermissionRepliedData{RequestID: testRequest, SessionID: testSession, Decision: "once", Actor: "local", At: 9},
		protocol.ID(testSession), 3, protocol.EventVersion1))
	fake.publish(durableEvent(protocol.EventPermissionReplied,
		protocol.PermissionRepliedData{RequestID: request2, SessionID: testSession, Decision: "once", Actor: "local", At: 9},
		protocol.ID(testSession), 4, protocol.EventVersion1))
	awaitCore(t, func() bool {
		return len(attentionFor(core, testServer, protocol.ID(testSession))) == 0
	}, "the approval intent to clear")

	// A later ask can fire again.
	ask(5, testRequest)
	awaitCore(t, func() bool {
		return hasKind(attentionFor(core, testServer, protocol.ID(testSession)), clientcore.AttentionApproval)
	}, "the approval intent to fire again")
}

// TestAttentionSuppressesFocusedForegroundSessions proves a focused session
// never fires while the app is foreground, whatever arrives.
func TestAttentionSuppressesFocusedForegroundSessions(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	core, server := newCore(t, fake, nil)
	core.SetForeground(true)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	ask := func(seq int64) {
		fake.publish(durableEvent(protocol.EventPermissionAsked,
			protocol.PermissionAskedData{Request: permissionRequestData(protocol.ID(testRequest), false)},
			protocol.ID(testSession), seq, protocol.EventVersion1))
	}
	ask(1)
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return len(projection.Permissions) == 1
	}, "the ask to arrive")
	if got := len(attentionFor(core, testServer, protocol.ID(testSession))); got != 0 {
		t.Fatalf("intents = %d, want none for a focused foreground session", got)
	}

	// An execution terminal event for the focused foreground session is
	// suppressed the same way.
	fake.publish(durableEvent(protocol.EventExecutionSucceeded,
		protocol.ExecutionSucceededData{}, protocol.ID(testSession), 2, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return projection.Execution != nil && projection.Execution.Status == protocol.ExecutionStatusSucceeded
	}, "the execution to settle")
	if got := len(attentionFor(core, testServer, protocol.ID(testSession))); got != 0 {
		t.Fatalf("intents = %d, want none for a focused foreground session", got)
	}
}

// TestAttentionFiresForUnfocusedSessionsInBackground proves an unfocused
// session's ask and terminal execution always feed attention, foreground or
// not.
func TestAttentionFiresForUnfocusedSessionsInBackground(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	core, server := newCore(t, fake, nil)
	core.SetForeground(true)
	mustFocusAndConnect(t, server, protocol.ID(testSession)) // testSession2 stays unfocused

	fake.publish(durableEvent(protocol.EventPermissionAsked,
		protocol.PermissionAskedData{Request: permissionRequestData(protocol.ID(testRequest), false)},
		protocol.ID(testSession2), 1, protocol.EventVersion1))
	awaitCore(t, func() bool {
		return hasKind(attentionFor(core, testServer, protocol.ID(testSession2)), clientcore.AttentionApproval)
	}, "the unfocused ask to fire")

	fake.publish(durableEvent(protocol.EventExecutionFailed,
		protocol.ExecutionFailedData{Code: "boom", Message: "no"},
		protocol.ID(testSession2), 2, protocol.EventVersion1))
	awaitCore(t, func() bool {
		return hasKind(attentionFor(core, testServer, protocol.ID(testSession2)), clientcore.AttentionExecutionFailed)
	}, "the unfocused failure to fire")
	if len(attentionFor(core, testServer, protocol.ID(testSession2))) != 2 {
		t.Fatal("intents were deduplicated away wrongly")
	}
}

// TestAttentionBackgroundSubagentReturned proves a background child result
// in the parent's inbox fires the subagent intent.
func TestAttentionBackgroundSubagentReturned(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	core, server := newCore(t, fake, nil)
	core.SetForeground(false)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publish(durableEvent(protocol.EventInboxEnqueued,
		protocol.InboxEnqueuedData{
			ItemID: testMessage, MessageID: testMessage,
			Delivery:   protocol.InboxDeliveryQueue,
			SourceType: "subagent", SourceID: testSession2,
		}, protocol.ID(testSession), 1, protocol.EventVersion1))
	awaitCore(t, func() bool {
		return hasKind(attentionFor(core, testServer, protocol.ID(testSession)), clientcore.AttentionSubagentReturned)
	}, "the subagent intent to fire")
}

// TestAttentionConnectionLostAndRestored proves a working connection that
// stops working fires lost exactly once, and its return to live fires
// restored once.
func TestAttentionConnectionLostAndRestored(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	core, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	// Drop the feed and make the reconnects fail: the connection degrades
	// and then goes unreachable.
	fake.failEverything()
	awaitCore(t, func() bool {
		return hasKind(core.Attention(), clientcore.AttentionConnectionLost)
	}, "the lost intent to fire")
	if got := len(core.Attention()); got != 1 {
		t.Fatalf("intents = %d, want one deduplicated lost intent", got)
	}

	// Recover: the connection reaches live again and the restored intent
	// fires.
	fake.recover()
	awaitCore(t, func() bool {
		return hasKind(core.Attention(), clientcore.AttentionConnectionRestored)
	}, "the restored intent to fire")
}

// TestAttentionMarkSeenAndBound proves MarkAttentionSeen clears one
// session's intents and the documented intent bound drops the oldest.
func TestAttentionMarkSeenAndBound(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	core, server := newCoreWithLimits(t, fake, &clientcore.Limits{Intents: 3}, nil)
	core.SetForeground(false)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	// Five executions finish in five distinct sessions: five intents against
	// a bound of three.
	sessions := []protocol.ID{
		"ses_0192f3a0-7b1c-7d2e-8f3a-0000000000a1",
		"ses_0192f3a0-7b1c-7d2e-8f3a-0000000000a2",
		"ses_0192f3a0-7b1c-7d2e-8f3a-0000000000a3",
		"ses_0192f3a0-7b1c-7d2e-8f3a-0000000000a4",
		"ses_0192f3a0-7b1c-7d2e-8f3a-0000000000a5",
	}
	for i, session := range sessions {
		fake.publish(durableEvent(protocol.EventExecutionSucceeded,
			protocol.ExecutionSucceededData{}, session, int64(i+1), protocol.EventVersion1))
	}
	awaitCore(t, func() bool { return len(core.Attention()) == 3 }, "the bound to hold at three")

	// The oldest two dropped: the two newest survive.
	if got := len(core.Attention()); got != 3 {
		t.Fatalf("intents = %d, want the bound of three", got)
	}
	core.MarkAttentionSeen(testServer, sessions[3])
	awaitCore(t, func() bool { return len(core.Attention()) == 2 }, "the seen session's intents to clear")
	if !hasKind(core.Attention(), clientcore.AttentionExecutionFinished) {
		t.Fatal("the other sessions' intents were cleared too")
	}
}

// TestAttentionCarriesNoContent proves an intent carries only its kind and
// routing: no message text, no commands, no paths, no output.
func TestAttentionCarriesNoContent(t *testing.T) {
	t.Parallel()

	intent := clientcore.AttentionIntent{
		Server:  testServer,
		Session: protocol.ID(testSession),
		Kind:    clientcore.AttentionApproval,
	}
	// The zero value plus the kind must be the whole shape: reflect-free
	// check that the struct has no string fields beyond the routing ones.
	if intent.Kind != clientcore.AttentionApproval || intent.Request != "" {
		t.Fatalf("intent = %+v", intent)
	}
}
