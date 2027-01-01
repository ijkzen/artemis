//go:build e2e

package e2e_test

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// TestSessionBadgesShowOnTheSidebar drives the real window through the
// badge states a session row carries, over the real daemon and the
// scripted model:
//
//   - a pending ask swaps the row's relative time for the awaiting-approval
//     pill, and Allow returns the time (badge over time);
//   - a running row keeps its time beside the running marker (state and
//     time coexist);
//   - a failed turn leaves the row quiet with its time intact — the wire's
//     session status carries no failed row state, so the failure lives in
//     the session's banner, not on the row.
//
// The segments share one app fixture, each on its own session, so a marker
// seen in a row's subtree names the segment's session.
func TestSessionBadgesShowOnTheSidebar(t *testing.T) {
	gate := make(chan struct{})
	var openGate sync.Once
	releaseGate := func() { openGate.Do(func() { close(gate) }) }
	defer releaseGate()
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "read", Args: `{"path":".env"}`}}},
			{Text: []string{"the secret is yours"}},
			{Text: []string{"slow reply"}, Gate: gate},
			{Status: 400, Err: "bad prompt rejected"},
			{Match: "recover badge prompt", Text: []string{"recovered reply"}},
		},
		workspaceFiles: map[string]string{
			".env":      "SECRET_TOKEN=e2e-token-value\n",
			"README.md": "# e2e workspace\n",
		},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	// --- Segment one: the awaiting-approval pill trades away the time. ---
	f.typeComposer("approval badge prompt")
	f.press("primary-send")
	f.waitTree(15*time.Second, "the approval dock to appear", func(s *treeSnapshot) bool {
		return s.byKey("approval-options") != nil
	})
	approvalID := f.latestSessionID()
	rowKey := "ses-shell-" + approvalID
	f.waitTree(10*time.Second, "the row's awaiting-approval pill", func(s *treeSnapshot) bool {
		return s.byLabel("Awaiting approval") != nil && !s.subtreeHasText(rowKey, "just now")
	})

	// Allow submits: the tool runs, the turn completes, and the pill gives
	// the row its time back.
	f.press("approval-option-0")
	f.waitTree(30*time.Second, "the turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("the secret is yours")
	})
	f.waitTree(10*time.Second, "the pill to clear and the time to return", func(s *treeSnapshot) bool {
		return s.byLabel("Awaiting approval") == nil && s.subtreeHasText(rowKey, "just now")
	})

	// --- Segment two: a running row keeps its time. ---
	f.press("new-session")
	f.typeFreshDraftPrompt("slow badge prompt")
	f.press("primary-send")
	slowID := f.latestSessionID()
	slowRow := "ses-shell-" + slowID
	f.waitTree(15*time.Second, "the running marker beside the time", func(s *treeSnapshot) bool {
		return s.subtreeHasText(slowRow, "Running") && s.subtreeHasText(slowRow, "just now")
	})
	releaseGate()
	f.waitTree(30*time.Second, "the slow turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("slow reply")
	})
	f.waitTreeOk(5*time.Second, func(s *treeSnapshot) bool {
		return !s.subtreeHasText(slowRow, "Running")
	})

	// --- Segment three: a failed turn leaves the row failed — the red
	// marker rides the row while the failure banner names the reason, and
	// the time stays beside it.
	f.press("new-session")
	f.typeFreshDraftPrompt("failing badge prompt")
	f.press("primary-send")
	f.waitTree(20*time.Second, "the failure banner", func(s *treeSnapshot) bool {
		return s.byKey("session-failure-dismiss") != nil
	})
	failedID := f.latestSessionID()
	failedRow := "ses-shell-" + failedID
	f.waitTree(10*time.Second, "the failed marker beside the time", func(s *treeSnapshot) bool {
		return s.subtreeHasText(failedRow, "Failed") && s.subtreeHasText(failedRow, "just now")
	})
	// A follow-up turn opens the next execution: the marker clears. The
	// failed turn paused the queue, so a follow-up that joined it needs the
	// banner's resume first.
	f.typeComposer("recover badge prompt")
	f.press("primary-send")
	if !f.waitTreeOk(2*time.Second, func(s *treeSnapshot) bool {
		return !s.subtreeHasText(failedRow, "Failed")
	}) {
		if s := f.client.tree(f.winID); s.byKey("queue-resume") != nil {
			f.press("queue-resume")
		}
	}
	f.waitTree(30*time.Second, "the failed marker to clear on the next run", func(s *treeSnapshot) bool {
		return !s.subtreeHasText(failedRow, "Failed")
	})
}

// latestSessionID returns the daemon listing's newest session: the one the
// last composer send created.
func (f *appFixture) latestSessionID() string {
	f.t.Helper()
	ids := f.sessionIDs()
	if len(ids) == 0 {
		f.t.Fatalf("no sessions after the composer send")
	}
	return ids[0]
}

// typeFreshDraftPrompt waits until the composer belongs to a fresh draft page
// (new-session's async prepare finishes asynchronously, and the previous
// session's composer is already mounted while prepare is in flight), types
// text, and verifies it survived in the editor before returning.
func (f *appFixture) typeFreshDraftPrompt(text string) {
	f.t.Helper()
	f.waitTree(15*time.Second, "fresh draft composer page", func(s *treeSnapshot) bool {
		n := s.byRolePrefix("textField", composerInputPrefix)
		return n != nil && strings.Contains(n.Placeholder, "Ask Artemis")
	})
	for attempt := 0; attempt < 3; attempt++ {
		f.typeComposer(text)
		if f.waitTreeOk(3*time.Second, func(s *treeSnapshot) bool {
			n := s.byRolePrefix("textField", composerInputPrefix)
			return n != nil && strings.Contains(n.Value, text) && composerIdle(s)
		}) {
			return
		}
	}
	f.t.Fatalf("draft text %q did not stick in composer", text)
}
