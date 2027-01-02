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

// TestComposerStopKeepsPromptAndSendsNext protects ZCode's stop semantics:
// while the model request is held open, Stop interrupts the execution and the
// interrupted prompt stays in the transcript (never re-queued, no paused-queue
// banner when nothing else is queued) under a Stopped header. The next prompt
// then starts a fresh turn instead of re-running the stopped prompt.
func TestComposerStopKeepsPromptAndSendsNext(t *testing.T) {
	t.Parallel()

	gate := make(chan struct{})
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Text: []string{"working"}, Gate: gate},
			{Text: []string{"next reply"}},
		},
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
	if !f.stub.waitScriptTurn(0, 10*time.Second) {
		t.Fatal("the held model request never reached the stub")
	}
	f.press("primary-stop")

	f.waitTree(15*time.Second, "the run to end, Send to return and Stopped to show", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("Stopped") && s.hasText("hold this")
	})
	if row := f.client.tree(f.winID).byKeyPrefix("queue-row-"); row != nil {
		t.Fatal("the interrupted message was put back into the queue after stop")
	}
	if f.client.tree(f.winID).hasText("The queue was paused") {
		t.Fatal("a paused-queue banner showed when no other messages were queued")
	}

	f.typeComposer("next prompt")
	f.press("primary-send")
	f.waitTree(20*time.Second, "the next prompt to finish with its reply", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("next reply") && s.byKeyPrefix("queue-row-") == nil
	})
	if got := f.stub.completions(); got != 2 {
		t.Errorf("stub completions = %d, want 2 (held attempt then new next prompt, no re-run of prompt 1)", got)
	}
}

// TestStopWithQueuedRemainderAndHeldSendChoice protects ZCode's held-queue
// behavior: other queued prompts stay queued and paused on Stop (the stopped
// prompt stays in the transcript), and sending a new message while held opens
// the clear/keep confirmation dialog. Keep sends the new prompt immediately
// while the old queue stays paused, and Continue drains the old queue later.
func TestStopWithQueuedRemainderAndHeldSendChoice(t *testing.T) {
	t.Parallel()

	gate := make(chan struct{})
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Text: []string{"working"}, Gate: gate},
			{Text: []string{"brand new reply"}},
			{Text: []string{"queued after reply"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	f.typeComposer("alpha prompt")
	f.press("primary-send")
	f.waitTree(15*time.Second, "Stop to appear", func(s *treeSnapshot) bool {
		return s.byKey("primary-stop") != nil
	})
	if !f.stub.waitScriptTurn(0, 10*time.Second) {
		t.Fatal("the first model request never reached the held gate")
	}
	f.typeComposer("second queued")
	f.press("primary-send")
	f.waitTree(10*time.Second, "second prompt to sit in queue", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("queue-row-") != nil
	})

	f.press("primary-stop")
	f.waitTree(15*time.Second, "remainder queue paused and alpha bubble kept", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("The queue was paused") && s.hasText("alpha prompt")
	})
	// Exactly one queue row remains (second queued), not the interrupted prompt.
	snap := f.client.tree(f.winID)
	if !snap.hasText("second queued") {
		t.Fatal("the still-queued prompt did not stay in the queue")
	}

	f.typeComposer("brand new")
	f.press("primary-send")
	f.waitTree(10*time.Second, "held-queue send confirmation dialog", func(s *treeSnapshot) bool {
		return s.byKey("held-queue-keep") != nil && s.hasText("Clear the 1 previously queued messages?")
	})
	f.press("held-queue-keep")
	close(gate)
	f.waitTree(20*time.Second, "new prompt answered while old queue stays held", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("brand new reply") && s.byKeyPrefix("queue-row-") != nil
	})

	f.press("queue-resume")
	f.waitTree(20*time.Second, "remaining queued prompt drained after Continue", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("queued after reply") && s.byKeyPrefix("queue-row-") == nil
	})
}

// TestQueuedWhileRunningThenRelease protects queue management: queued
// items can be withdrawn individually; multiple queued items wait in the
// panel without appearing in the transcript, then drain in FIFO order
// once the running turn finishes.
func TestQueuedWhileRunningThenRelease(t *testing.T) {
	t.Parallel()

	gate := make(chan struct{})
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Text: []string{"first reply"}, Gate: gate},
			{Text: []string{"second reply"}},
			{Text: []string{"third reply"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	f.typeComposer("alpha prompt")
	f.press("primary-send")
	f.waitTree(15*time.Second, "the run to start", func(s *treeSnapshot) bool {
		return s.byKey("primary-stop") != nil
	})
	if !f.stub.waitScriptTurn(0, 10*time.Second) {
		t.Fatal("the first model request never reached the held gate")
	}

	// One queued message can be withdrawn with its own Remove button.
	f.typeComposer("withdraw me")
	f.waitTree(10*time.Second, "Queue message to appear", func(s *treeSnapshot) bool {
		button := s.byKey("primary-send")
		return button != nil && button.Label == "Queue message"
	})
	f.press("primary-send")
	removeBtn := f.waitTree(10*time.Second, "the withdraw row's remove button", func(s *treeSnapshot) bool {
		return s.hasText("withdraw me") && s.byRole("button", "Remove queued message") != nil
	}).byRole("button", "Remove queued message")
	f.pressNode(removeBtn)
	f.waitTree(10*time.Second, "the withdrawn row to leave", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("queue-row-") == nil
	})

	// Queue two messages while the first turn is still held: the panel
	// lists them in order, and neither is in the transcript yet.
	f.typeComposer("beta prompt")
	f.press("primary-send")
	f.typeComposer("gamma prompt")
	f.waitTree(10*time.Second, "Queue message again", func(s *treeSnapshot) bool {
		button := s.byKey("primary-send")
		return button != nil && button.Label == "Queue message"
	})
	f.press("primary-send")
	f.waitTree(10*time.Second, "two queued rows", func(s *treeSnapshot) bool {
		return queueRowCount(s) == 2 && s.hasText("beta prompt") && s.hasText("gamma prompt")
	})
	tree := f.client.tree(f.winID)
	if tree.subtreeHasText("transcript-list", "beta prompt") || tree.subtreeHasText("transcript-list", "gamma prompt") {
		t.Error("a queued prompt rendered in the transcript before delivery")
	}

	close(gate)
	f.waitTree(30*time.Second, "the queue to drain to completion", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("third reply") && queueRowCount(s) == 0
	})

	// The two queued prompts delivered back-to-back share a turn group in
	// the transcript, whose earlier assistant reply sits inside the work
	// fold: expanding the folds renders it too.
	f.expandHistoryFolds()
	f.waitTree(5*time.Second, "the folded replies to render", func(s *treeSnapshot) bool {
		return s.hasText("first reply") && s.hasText("second reply") && s.hasText("third reply")
	})

	// The server recorded the three assistant replies in FIFO order.
	sids := f.sessionIDs()
	var syncOut struct {
		Messages []struct {
			Role string `json:"role"`
			Text string `json:"text"`
		} `json:"messages"`
	}
	if err := f.api.do("GET", "/api/v1/sessions/"+sids[0]+"/sync", nil, &syncOut); err != nil {
		t.Fatalf("sync session: %v", err)
	}
	var replies []string
	for _, m := range syncOut.Messages {
		if m.Role == "assistant" && m.Text != "" {
			replies = append(replies, m.Text)
		}
	}
	if strings.Join(replies, "|") != "first reply|second reply|third reply" {
		t.Errorf("server assistant replies = %q, want first|second|third in FIFO order", replies)
	}

	// The last model request's message history carries the three prompts
	// in alpha -> beta -> gamma order.
	reqs := f.stub.recorded()
	if len(reqs) == 0 {
		t.Fatal("no model requests recorded")
	}
	last := reqs[len(reqs)-1]
	wants := []string{"alpha prompt", "beta prompt", "gamma prompt"}
	order := make([]int, len(wants))
	for k, want := range wants {
		order[k] = -1
		for i, m := range last.Messages {
			if m.Role == "user" && strings.Contains(string(m.Content), want) {
				order[k] = i
				break
			}
		}
	}
	if !(order[0] >= 0 && order[0] < order[1] && order[1] < order[2]) {
		t.Errorf("model message prompt positions = %v, want alpha < beta < gamma", order)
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

// queueRowCount counts the top-level queue rows by their one Remove
// button each (the row container itself emits no a11y node).
func queueRowCount(s *treeSnapshot) int {
	n := 0
	for i := range s.Nodes {
		k := s.Nodes[i].keyString
		if s.Nodes[i].Role == "button" && strings.HasPrefix(k, "queue-row-") && strings.HasSuffix(k, "-remove") {
			n++
		}
	}
	return n
}
