//go:build e2e

package e2e_test

import (
	"strings"
	"testing"
	"time"
)

// composerIdle reports the composer's post-turn state: the primary action
// says Send again (no Stop, no Queue message). The button may stay
// disabled while the draft is empty — that is its own design — so only
// the label is the completion signal.
func composerIdle(s *treeSnapshot) bool {
	button := s.byKey("primary-send")
	return button != nil && button.Label == "Send"
}

// TestDraftSendStreamsAndCompletes protects the flagship loop: a prompt
// typed into the draft composer creates a real session, the scripted
// model's deltas stream into the transcript, the run completes and the
// composer's primary action returns to Send, the daemon's background
// title request takes the scripted title, and the sidebar row shows it.
func TestDraftSendStreamsAndCompletes(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"Hello ", "from ", "the stub."}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})

	// The project row switches the shell to the workspace's draft page.
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	f.typeComposer("Build a greeting.")
	f.press("primary-send")

	// The reply streams into the transcript; deltas may render as
	// separate nodes, so match the ends of the text.
	f.waitTree(20*time.Second, "the scripted reply to render", func(s *treeSnapshot) bool {
		return s.hasText("Hello") && s.hasText("stub")
	})
	f.waitTree(20*time.Second, "the prompt bubble to render", func(s *treeSnapshot) bool {
		return s.hasText("Build a greeting.")
	})

	// The run completes: the primary action is Send again.
	f.waitTree(20*time.Second, "the composer to return to Send", composerIdle)

	// The title request was answered out of band and named the row.
	f.waitTree(20*time.Second, "the sidebar row to take the scripted title", func(s *treeSnapshot) bool {
		return s.byLabel("Session E2E Session") != nil
	})

	if got := f.stub.consumed(); got != 1 {
		t.Errorf("the stub answered %d scripted turns, want 1", got)
	}
}

// TestComposerStopInterruptsTheRun protects the stop path: while the
// model streams (here: holds the stream open), the primary action becomes
// Stop; pressing it interrupts the execution, pauses the queue, and keeps
// the interrupted message queued for a later release.
func TestComposerStopInterruptsTheRun(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"working"}, Hold: 60 * time.Second}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	f.typeComposer("hold this")
	f.press("primary-send")

	f.waitTree(15*time.Second, "Stop to appear", func(s *treeSnapshot) bool {
		return s.byKey("primary-stop") != nil
	})
	f.press("primary-stop")

	// The run ends, the queue pauses with a reason, and the interrupted
	// message stays queued.
	f.waitTree(15*time.Second, "the run to end and Send to return", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("The queue was paused")
	})
	if row := f.client.tree(f.winID).byKeyPrefix("queue-row-"); row == nil {
		t.Error("the interrupted message is not queued after the stop")
	}
}

// TestQueuedWhileRunningThenRelease protects the queue path: a message
// sent while the agent runs queues, the queue panel lists it, and when
// the running turn finishes the queue drains in order as the next turn.
// The first turn holds the stream open long enough that the queueing and
// its checks stay inside the hold even on a loaded machine.
func TestQueuedWhileRunningThenRelease(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Text: []string{"first reply"}, Hold: 20 * time.Second},
			{Text: []string{"second reply"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	f.typeComposer("alpha prompt")
	f.press("primary-send")
	f.waitTree(30*time.Second, "the run to start", func(s *treeSnapshot) bool {
		return s.byKey("primary-stop") != nil
	})

	f.typeComposer("beta prompt")
	f.waitTree(10*time.Second, "Queue message to appear", func(s *treeSnapshot) bool {
		button := s.byKey("primary-send")
		return button != nil && button.Label == "Queue message"
	})
	f.press("primary-send")

	// The queue panel lists the held message with its text and the row's
	// own controls: the queued prompt stays editable surface until the
	// delivery begins.
	f.waitTree(10*time.Second, "the queued row to appear", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("queue-row-") != nil &&
			s.hasText("beta prompt") && s.byLabel("Remove queued message") != nil
	})

	// When the running turn ends, the queue drains in order.
	f.waitTree(60*time.Second, "the queued turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("second reply")
	})
	if row := f.client.tree(f.winID).byKeyPrefix("queue-row-"); row != nil {
		t.Errorf("the queue did not drain: %s still listed", row.keyString)
	}
}

// TestFollowUpTurnRunsAgain protects the multi-turn path: after a turn
// completes, a follow-up prompt streams a second scripted reply into the
// same session.
func TestFollowUpTurnRunsAgain(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Text: []string{"alpha reply"}},
			{Text: []string{"beta reply"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	f.typeComposer("alpha prompt")
	f.press("primary-send")
	f.waitTree(20*time.Second, "the first reply", func(s *treeSnapshot) bool {
		return s.hasText("alpha reply")
	})
	f.waitTree(20*time.Second, "the composer to return to Send after turn one", composerIdle)

	f.typeComposer("beta prompt")
	f.press("primary-send")
	f.waitTree(20*time.Second, "the second reply", func(s *treeSnapshot) bool {
		return s.hasText("beta reply")
	})

	// Both prompts stay in the transcript.
	tree := f.client.tree(f.winID)
	if !tree.hasText("alpha prompt") || !tree.hasText("beta prompt") {
		t.Errorf("the transcript lost an earlier prompt\n%s", tree.summarize(150))
	}
	if got := f.stub.consumed(); got != 2 {
		t.Errorf("the stub answered %d scripted turns, want 2", got)
	}
}

// waitComposer waits for the draft composer's editor and asserts it is an
// editable text field.
func (f *appFixture) waitComposer() {
	f.t.Helper()
	f.waitTree(10*time.Second, "the composer editor", func(s *treeSnapshot) bool {
		return s.byRolePrefix("textField", composerInputPrefix) != nil
	})
}

// LabelContains reports whether the label holds sub.
func (n *treeNode) LabelContains(sub string) bool {
	return strings.Contains(n.Label, sub)
}
