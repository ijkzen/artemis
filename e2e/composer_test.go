//go:build e2e

package e2e_test

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

// The composer's real-window behavior: the slash panel's keyboard flow and
// the skill token it fills, the workspace's prompt history, steering a
// running execution with Cmd+Enter, the pickers, the effort cycling, and
// the context card. Typing lands through the editor the way a user's
// keystrokes do: a click places the focus and the caret, then text events.

// focusComposer places the caret in the draft editor with a real click.
func (f *appFixture) focusComposer() {
	f.t.Helper()
	editor := f.waitTree(5*time.Second, "the draft editor", func(s *treeSnapshot) bool {
		return s.byRolePrefix("textField", composerInputPrefix) != nil
	}).byRolePrefix("textField", composerInputPrefix)
	f.clickNode(editor)
}

// composerEditor returns the draft editor's node.
func (f *appFixture) composerEditor() *treeNode {
	f.t.Helper()
	editor := f.client.tree(f.winID).byRolePrefix("textField", composerInputPrefix)
	if editor == nil {
		f.t.Fatalf("no draft editor\n%s", f.client.tree(f.winID).summarize(80))
	}
	return editor
}

// typeRaw types text into the focused editor with real text events.
func (f *appFixture) typeRaw(text string) {
	f.t.Helper()
	f.client.rawInput(f.winID, inputEvent{Type: "text", Text: text})
	f.settle()
}

// TestComposerSlashAppliesByPointer protects the slash panel's pointer
// flow: a slash opens the panel over the card, a filter narrows it, the
// row's click applies its token into the draft, and a press outside
// closes the panel while the command word stays.
func TestComposerSlashAppliesByPointer(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.focusComposer()

	// The slash opens the panel; the built-in commands list.
	f.typeRaw("/")
	f.waitTree(5*time.Second, "the built-in command rows", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-init") != nil &&
			s.byKey("slash-row-command-reload") != nil
	})

	// A press outside closes the panel; the bare command word stays in
	// the draft.
	f.clickNode(f.client.tree(f.winID).byKey("session-list"))
	f.waitTree(5*time.Second, "the panel to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKeyPrefix("slash-row-command") == nil
	})
	if got := f.composerEditor().Value; got != "/" {
		t.Errorf("the draft after the outside press = %q, want the word kept", got)
	}

	// The draft's change reopens the panel over the extended word; the
	// filter narrows to the one match and the row's click applies its
	// token. "init" fuzzy-matches no other row, and the prompt command
	// fills the draft — /reload is a client action that runs instead.
	f.typeRaw("init")
	f.waitTree(5*time.Second, "the filter to leave only init", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-init") != nil &&
			s.byKey("slash-row-command-reload") == nil
	})
	f.pressNode(f.client.tree(f.winID).byKey("slash-row-command-init"))
	f.waitTree(5*time.Second, "the token to fill the draft", func(s *treeSnapshot) bool {
		return strings.Contains(f.composerEditor().Value, "init")
	})
}

// TestComposerSkillTokenFillsFromThePanel protects the skill token: a
// workspace skill lists in the panel's skill section, and choosing it
// fills the draft with the $<id> token.
func TestComposerSkillTokenFillsFromThePanel(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles: map[string]string{
			"README.md": "# e2e workspace\n",
			// The workspace skill file the panel's first fetch reads: the
			// seed has to exist before the app's once-per-run skills fetch
			// fires, which the draft's start races. The workspace's skills
			// root is .artemis/skills.
			".artemis/skills/e2e-skill/SKILL.md": "---\nname: e2e-skill\ndescription: a skill the suite made\n---\n\nUse this skill in tests.\n",
		},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.focusComposer()

	f.typeRaw("/")
	f.waitTree(10*time.Second, "the skill row to list", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-skill-e2e-skill") != nil
	})
	f.pressNode(f.client.tree(f.winID).byKey("slash-row-skill-e2e-skill"))
	f.waitTree(5*time.Second, "the token to fill the draft", func(s *treeSnapshot) bool {
		return strings.Contains(f.composerEditor().Value, "e2e-skill")
	})
}

// TestComposerSlashListsWorkspaceCommands protects the slash panel's
// workspace commands: a seeded .artemis/commands file lists with the
// built-ins, and choosing it fills the draft with the command token the
// server expands.
func TestComposerSlashListsWorkspaceCommands(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles: map[string]string{
			"README.md": "# e2e workspace\n",
			// The workspace command file the panel's once-per-workspace
			// fetch reads: the seed has to exist before the draft starts.
			".artemis/commands/e2e-review.md": "---\ndescription: Review the working tree\n---\n\nReview the tree carefully.\n",
		},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.focusComposer()

	f.typeRaw("/")
	row := f.waitTree(10*time.Second, "the workspace command row", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-e2e-review") != nil
	}).byKey("slash-row-command-e2e-review")
	f.pressNode(row)
	f.waitTree(5*time.Second, "the command to fill the draft", func(s *treeSnapshot) bool {
		return strings.Contains(f.composerEditor().Value, "e2e-review")
	})
}

// userTexts returns the user messages the stub saw, decoded.
func (s *stubServer) userTexts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, req := range s.requests {
		for _, msg := range req.Messages {
			if msg.Role != "user" {
				continue
			}
			var text string
			if err := json.Unmarshal(msg.Content, &text); err == nil {
				out = append(out, text)
			}
		}
	}
	return out
}

// TestQueueItemPromoteRunsNow protects the queue row's Steer action:
// promoting a queued item interrupts the running execution as superseded
// and runs the promoted item's prompt next (PromoteInboxItem).
func TestQueueItemPromoteRunsNow(t *testing.T) {
	t.Parallel()

	gate := make(chan struct{})
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Match: "hold this", Text: []string{"superseded reply"}, Gate: gate},
			{Match: "promote me now", Text: []string{"promoted reply"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.typeComposer("hold this")
	f.press("primary-send")
	if !f.stub.waitScriptTurn(0, 15*time.Second) {
		t.Fatal("the held model request never reached the stub")
	}
	f.waitTree(10*time.Second, "the session view for the held run", func(s *treeSnapshot) bool {
		return s.byKey("transcript-list") != nil
	})

	// Queue the item on the server so this promote-button case does not
	// depend on the composer's busy-label timing, then click the row's own
	// Steer/promote control in the window.
	sids := f.sessionIDs()
	if len(sids) != 1 {
		t.Fatalf("session IDs = %v, want one session", sids)
	}
	if err := f.api.do("POST", "/api/v1/sessions/"+sids[0]+"/prompt",
		map[string]any{"text": "promote me now", "delivery": "queue"}, nil); err != nil {
		t.Fatalf("queue the item to promote: %v", err)
	}
	isPromoteButton := func(n *treeNode) bool {
		return strings.HasPrefix(n.keyString, "queue-row-") && strings.HasSuffix(n.keyString, "-steer")
	}
	promoteBtn := f.waitTree(10*time.Second, "the queued row's promote button", func(s *treeSnapshot) bool {
		return s.find(isPromoteButton) != nil
	}).find(isPromoteButton)
	f.pressNode(promoteBtn)
	f.waitTree(10*time.Second, "the queue to empty as the item is promoted", func(s *treeSnapshot) bool {
		return queueRowCount(s) == 0
	})
	f.waitTree(30*time.Second, "the promoted run to finish and the queue to drain", func(s *treeSnapshot) bool {
		return composerIdle(s) && queueRowCount(s) == 0
	})
	f.expandHistoryFolds()
	f.waitTree(5*time.Second, "the promoted reply to render in the transcript", func(s *treeSnapshot) bool {
		return s.hasText("promoted reply")
	})
	joined := strings.Join(f.stub.userTexts(), "\n")
	if !strings.Contains(joined, "hold this") || !strings.Contains(joined, "promote me now") {
		t.Errorf("the model saw %q, want both the first and promoted prompts", joined)
	}
}

// TestComposerPickersModelEffortAndContext protects the composer's
// pickers and shortcuts: the context card shows and closes, the agent
// picker applies a profile, Cmd+M opens the model popover, choosing m2
// switches the chip, Cmd+T cycles the effort to Low, and a prompt sent
// with plain Enter reaches the provider on model m2 with reasoning
// effort low.
func TestComposerPickersModelEffortAndContext(t *testing.T) {
	// Not parallel: editor keys need this window to hold macOS focus.

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Text: []string{"a reply"}},
			{Text: []string{"model switch reply"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
		effortLevels:      true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	runTurnWithTool(f, "read the readme", "a reply")

	f.press("context-ring")
	f.waitTree(5*time.Second, "the context card", func(s *treeSnapshot) bool {
		return s.hasText("last turn") && s.hasText("Input") && s.hasText("Output")
	})
	f.clickNode(f.client.tree(f.winID).byKey("session-list"))
	f.waitTree(5*time.Second, "the context card to close", func(s *treeSnapshot) bool {
		return !f.client.tree(f.winID).hasText("last turn")
	})

	// The composer agent picker lists only main agents (Build and Plan); subagent
	// profiles General and Explore are never offered there.
	f.press("agent-picker")
	agent := f.client.tree(f.winID).byKey("agent-picker")
	f.chooseMenuNearAt(agent.Bounds.X+agent.Bounds.Width/2, agent.Bounds.Y, "Plan")
	f.waitTree(5*time.Second, "the agent chip to carry the choice", func(s *treeSnapshot) bool {
		return s.byLabel("Agent: Plan") != nil
	})

	// Cmd+M opens the model popover; m2 is chosen from its menu rows and
	// the popover stays open until its chip toggles it closed.
	f.pressKey("Cmd+M")
	f.waitTree(5*time.Second, "Cmd+M to open the model popover", func(s *treeSnapshot) bool {
		return s.byKey("model-effort-slider") != nil
	})
	m2row := f.waitTree(5*time.Second, "the m2 model row", func(s *treeSnapshot) bool {
		return s.find(func(n *treeNode) bool {
			return strings.HasPrefix(n.Role, "menuItem") && n.Label == "Scripted model two"
		}) != nil
	}).find(func(n *treeNode) bool {
		return strings.HasPrefix(n.Role, "menuItem") && n.Label == "Scripted model two"
	})
	f.pressNode(m2row)
	f.waitTree(5*time.Second, "the model chip to carry m2", func(s *treeSnapshot) bool {
		chip := s.byKey("model-picker")
		return chip != nil && strings.Contains(chip.Label, "Scripted model two")
	})
	f.press("model-picker")
	f.waitTree(5*time.Second, "the model popover to close", func(s *treeSnapshot) bool {
		return s.byKey("model-effort-slider") == nil
	})

	// Cmd+T cycles m2's effort from its default to Low; plain Enter sends.
	f.focusComposer()
	f.pressKey("Cmd+T")
	f.waitTree(5*time.Second, "Cmd+T to cycle effort to Low", func(s *treeSnapshot) bool {
		chip := s.byKey("model-picker")
		return chip != nil && strings.Contains(chip.Label, "Scripted model two") && strings.Contains(chip.Label, "Low")
	})
	f.typeComposer("turn on model two")
	f.pressKey("Enter")
	f.waitTree(20*time.Second, "the m2 turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("model switch reply")
	})

	for _, req := range f.stub.recorded() {
		for _, u := range req.userTexts() {
			if strings.Contains(u, "turn on model two") {
				if req.Model != "m2" || req.ReasoningEffort != "low" {
					t.Fatalf("model request = model %q effort %q, want m2/low", req.Model, req.ReasoningEffort)
				}
				return
			}
		}
	}
	t.Fatal("no recorded model request carried the m2 prompt")
}

// TestComposerCmdEnterSteersRunningTurn protects direct steering: while a
// model response is held open, Cmd+Enter sends the draft with steer
// delivery, the steer's text shows in the transcript immediately and the
// composer clears, and once the current step finishes the running
// execution picks up the steer and answers it on the next model call.
func TestComposerCmdEnterSteersRunningTurn(t *testing.T) {
	// Not parallel: editor keys need this window to hold macOS focus.

	gate := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	defer release()

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Text: []string{"first step reply"}, Gate: gate},
			{Text: []string{"steered reply"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.typeComposer("hold this")
	f.press("primary-send")
	// The held model request reaching the stub is the ground-truth signal
	// that the turn is running (independent of a single button frame).
	if !f.stub.waitScriptTurn(0, 15*time.Second) {
		t.Fatal("the held model request never reached the stub")
	}
	f.waitTree(15*time.Second, "the running session view with its prompt", func(s *treeSnapshot) bool {
		return s.byKey("transcript-list") != nil && s.subtreeHasText("transcript-list", "hold this")
	})

	f.typeComposer("steer now")
	f.focusComposer()
	f.pressKey("Cmd+Enter")
	f.waitTree(10*time.Second, "the steer to echo and the composer to clear before release", func(s *treeSnapshot) bool {
		ed := s.byRolePrefix("textField", composerInputPrefix)
		return ed != nil && ed.Value == "" && s.subtreeHasText("transcript-list", "steer now")
	})

	release()
	f.waitTree(30*time.Second, "the steered follow-up reply to finish the turn", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("steered reply")
	})
	joined := strings.Join(f.stub.userTexts(), "\n")
	if !strings.Contains(joined, "hold this") || !strings.Contains(joined, "steer now") {
		t.Errorf("the model saw %q, want both the initial prompt and the steer", joined)
	}
	if got := f.stub.completions(); got != 2 {
		t.Errorf("stub non-title completions = %d, want 2 (initial step plus steer step)", got)
	}
}

// TestComposerSlashKeyboardHistoryAndNewline protects the keyboard-only
// paths the real-window suite used to skip: Esc dismisses the slash panel
// keeping the word, Enter chooses the filtered candidate without sending,
// Shift+Enter inserts a newline instead of sending, plain Enter sends, and
// Up/Down in an empty draft walk the prompt history.
func TestComposerSlashKeyboardHistoryAndNewline(t *testing.T) {
	// Not parallel: editor keys need this window to hold macOS focus.

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"history reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.focusComposer()

	f.typeRaw("/")
	f.waitTree(5*time.Second, "the slash panel", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-init") != nil
	})
	f.pressKey("Escape")
	f.waitTree(5*time.Second, "Escape to close the panel and keep the word", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("slash-row-command-") == nil && f.composerEditor().Value == "/"
	})

	f.typeRaw("ini")
	f.waitTree(5*time.Second, "the filtered init row after reopening", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-init") != nil && s.byKey("slash-row-command-reload") == nil
	})
	f.pressKey("Enter")
	f.waitTree(5*time.Second, "Enter to choose the candidate without sending", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("slash-row-command-") == nil &&
			!strings.HasPrefix(f.composerEditor().Value, "/ini")
	})
	if len(f.sessionIDs()) != 0 {
		t.Fatal("choosing a slash candidate with Enter created a session")
	}

	// Shift+Enter inserts a newline; plain Enter sends the text.
	f.typeComposer("")
	f.focusComposer()
	f.typeRaw("first line")
	f.pressKey("Shift+Enter")
	f.typeRaw("second line")
	if got := f.composerEditor().Value; got != "first line\nsecond line" {
		t.Fatalf("Shift+Enter draft = %q, want a newline", got)
	}
	f.typeComposer("first history prompt")
	f.pressKey("Enter")
	f.waitTree(20*time.Second, "the prompt sent by Enter to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("history reply")
	})

	f.focusComposer()
	f.pressKey("Up")
	if got := f.composerEditor().Value; got != "first history prompt" {
		t.Fatalf("Up recall = %q, want the sent prompt", got)
	}
	f.pressKey("Down")
	if got := f.composerEditor().Value; got != "" {
		t.Fatalf("Down past newest = %q, want an empty draft", got)
	}
}

// TestComposerSlashReopensAfterOutsideDismiss protects slash reopening in
// a real window: clicking outside closes the panel, clearing the draft to
// non-slash and clicking back into the editor, then typing "/" opens it
// again and keeps it open across frames (parallel-safe: text events only).
func TestComposerSlashReopensAfterOutsideDismiss(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.focusComposer()
	f.typeRaw("/")
	f.waitTree(5*time.Second, "the initial slash panel", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-init") != nil
	})

	f.clickNode(f.client.tree(f.winID).byKey("session-list"))
	f.waitTree(5*time.Second, "the outside click to close the panel", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("slash-row-command-") == nil
	})
	f.typeComposer("")
	f.waitTree(5*time.Second, "the empty draft frame", func(s *treeSnapshot) bool {
		ed := s.byRolePrefix("textField", composerInputPrefix)
		return ed != nil && ed.Value == ""
	})

	f.focusComposer()
	f.typeRaw("/")
	f.waitTree(5*time.Second, "the slash panel to reopen", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-init") != nil && s.byKey("slash-row-command-reload") != nil
	})
	for range 3 {
		f.settle()
		if f.client.tree(f.winID).byKey("slash-row-command-init") == nil {
			t.Fatal("the reopened slash panel closed again on a later frame")
		}
	}
}
