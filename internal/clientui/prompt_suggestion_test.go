package clientui_test

import (
	"context"
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/protocol"
)

// TestPromptSuggestionControllerLifecycle protects the shared UI controller
// contract: one in-flight query per key, no retry storm on failure, cancelled
// upstream context when draft becomes non-empty or config turns off, stale
// deliver ignored after revision switch, and Accept fills only once.
func TestPromptSuggestionControllerLifecycle(t *testing.T) {
	t.Parallel()

	type call struct {
		sessionID string
		revision  int64
		ctx       context.Context
		deliver   func(string, bool)
	}
	var calls []call
	start := func(ctx context.Context, sessionID string, revision int64, deliver func(string, bool)) {
		calls = append(calls, call{sessionID, revision, ctx, deliver})
	}

	c := &clientui.PromptSuggestionController{Start: start}
	c.Sync("s1", 10, true, true, true)
	c.Sync("s1", 10, true, true, true)
	if len(calls) != 1 {
		t.Fatalf("duplicate Sync started %d calls, want 1", len(calls))
	}
	if got := c.Display(true); got != "" {
		t.Fatalf("Display before delivery = %q, want empty", got)
	}
	calls[0].deliver("run tests", true)
	if got := c.Display(true); got != "run tests" {
		t.Fatalf("Display = %q, want run tests", got)
	}
	if got := c.Display(false); got != "" {
		t.Fatalf("Display with non-empty draft = %q, want hidden", got)
	}
	// Draft non-empty hides without re-requesting on return to empty.
	c.Sync("s1", 10, true, true, false)
	c.Sync("s1", 10, true, true, true)
	if len(calls) != 1 || c.Display(true) != "run tests" {
		t.Fatalf("after draft round-trip calls=%d display=%q, want cached suggestion kept and 1 call", len(calls), c.Display(true))
	}
	if got := c.Accept(); got != "run tests" {
		t.Fatalf("Accept = %q", got)
	}
	c.Sync("s1", 10, true, true, true)
	if len(calls) != 1 || c.Display(true) != "" {
		t.Fatalf("Accept should not re-fetch same revision: calls=%d display=%q", len(calls), c.Display(true))
	}

	// Revision change starts one new fetch; late deliver from old key is ignored.
	c.Sync("s1", 11, true, true, true)
	if len(calls) != 2 {
		t.Fatalf("revision 11 calls = %d, want 2", len(calls))
	}
	calls[0].deliver("stale", true) // ignored anyway because already completed; test in-flight below:
	// Suppressed result marks key attempted: no per-frame retry.
	calls[1].deliver("", false)
	c.Sync("s1", 11, true, true, true)
	c.Sync("s1", 11, true, true, true)
	if len(calls) != 2 {
		t.Fatalf("suppressed result retried %d times, want 2 calls total", len(calls))
	}

	// New key with slow delivery: typing cancels HTTP/model ctx and ignores late reply.
	c.Sync("s1", 12, true, true, true)
	if len(calls) != 3 {
		t.Fatalf("key 12 calls = %d, want 3", len(calls))
	}
	c.Sync("s1", 12, true, true, false) // user typed
	select {
	case <-calls[2].ctx.Done():
	default:
		t.Fatal("typing with non-empty draft did not cancel in-flight ctx")
	}
	calls[2].deliver("late ghost", true)
	if c.Display(true) != "" {
		t.Fatalf("canceled late delivery displayed text: %q", c.Display(true))
	}

	// Disabled setting never starts a fetch, and turning it off hides an
	// already-delivered suggestion immediately and blocks Accept.
	c.Sync("s1", 13, false, true, true)
	if len(calls) != 3 {
		t.Fatalf("disabled controller started %d calls, want 0 new", len(calls)-3)
	}
	c.Sync("s1", 14, true, true, true)
	calls[3].deliver("fresh visible", true)
	c.Sync("s1", 14, true, true, true)
	if c.Display(true) != "fresh visible" {
		t.Fatalf("pre-toggle Display = %q, want fresh visible", c.Display(true))
	}
	c.Sync("s1", 14, false, true, true)
	if c.Display(true) != "" || c.Accept() != "" {
		t.Fatalf("disabling after delivery still shows/accepts suggestion: %q", c.Display(true))
	}
}

// TestPromptSuggestionSessionEligibleGates proves session gating mirrors the
// contract across desktop and mobile (root, not busy, no asks/compaction).
func TestPromptSuggestionSessionEligibleGates(t *testing.T) {
	t.Parallel()

	base := clientcore.SessionProjection{Watermark: 42}
	base.Session.ID = protocol.ID("ses_1")
	base.Session.Status = protocol.SessionStatusIdle

	if id, rev, ok := clientui.PromptSuggestionSessionEligible(base); !ok || id != "ses_1" || rev != 42 {
		t.Fatalf("idle root = (%q, %d, %v), want eligible", id, rev, ok)
	}
	busyStatus := base
	busyStatus.Session.Status = protocol.SessionStatusBusy
	if _, _, ok := clientui.PromptSuggestionSessionEligible(busyStatus); ok {
		t.Error("busy session status marked eligible")
	}
	runningExec := base
	runningExec.Execution = &protocol.ExecutionState{Status: protocol.ExecutionStatusRunning}
	if _, _, ok := clientui.PromptSuggestionSessionEligible(runningExec); ok {
		t.Error("running execution marked eligible")
	}
	queued := base
	queued.Inbox = make([]protocol.InboxItem, 1)
	if _, _, ok := clientui.PromptSuggestionSessionEligible(queued); ok {
		t.Error("non-empty inbox queue marked eligible")
	}
	asks := base
	asks.Questions = make([]protocol.Question, 1)
	if _, _, ok := clientui.PromptSuggestionSessionEligible(asks); ok {
		t.Error("pending question marked eligible")
	}
	child := base
	child.Session.ParentID = protocol.NewOptID(protocol.ID("ses_parent"))
	if _, _, ok := clientui.PromptSuggestionSessionEligible(child); ok {
		t.Error("child session with parentID marked eligible")
	}
}
