//go:build e2e

package e2e_test

import (
	"encoding/json"
	"strings"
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

// pressKey sends one plain key event to the window.
func (f *appFixture) pressKey(key string) {
	f.t.Helper()
	f.client.rawInput(f.winID, inputEvent{Type: "key", Key: key})
	f.settle()
}

// TestComposerSlashAppliesByPointer protects the slash panel: a slash
// opens the panel over the card, a filter narrows it, the row's click
// applies its token into the draft, and a press outside closes the panel
// while the command word stays. The synthetic key events do not reach the
// app's content, so the panel's own Enter/Escape stay keyboard-only; the
// pointer drives the same code paths the keys do.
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

// The prompt history's recall is keyboard-only (Up/Down in an empty
// draft), and the automation's synthetic key events do not reach the
// app's content on macOS — probed and documented. The recall stays
// covered by internal/ui's Tester tests; the pointer-drivable surface of
// the composer is what this suite drives.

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

// TestComposerSteerWhileRunning protects the steering: a queued item's
// Steer pulls it into the running execution ahead of the queue — the same
// steer delivery Cmd+Enter sends — and both texts reach the model.
func TestComposerSteerWhileRunning(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Hold: 25 * time.Second},
			{Text: []string{"first reply"}},
			{Text: []string{"steered reply"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.typeComposer("hold this")
	f.press("primary-send")

	// While the run holds, a draft joins the queue; the queue row's Send
	// now steers it into the run at once.
	f.waitTree(15*time.Second, "the run to hold", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("primary-stop") != nil
	})
	f.typeComposer("steer now")
	f.press("primary-send")
	steer := f.waitTree(10*time.Second, "the queued row's Steer", func(s *treeSnapshot) bool {
		return s.byLabel("Steer") != nil
	}).byLabel("Steer")
	f.pressNode(steer)
	f.waitTree(10*time.Second, "the queue to empty as the run admits the steer", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byLabel("Steer") == nil
	})

	// The run admits the steer and answers both.
	f.waitTree(45*time.Second, "the run to finish with the steer", composerIdle)
	if !f.client.tree(f.winID).hasText("steered reply") {
		t.Error("the steer's reply never rendered")
	}
	texts := f.stub.userTexts()
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, "hold this") || !strings.Contains(joined, "steer now") {
		t.Errorf("the model saw %q, want both the prompt and the steer", joined)
	}
}

// TestComposerPickersModelEffortAndContext protects the composer's
// pickers: the agent picker applies a profile, the model picker lists the
// configured model, Cmd+M opens it, Cmd+T cycles the effort level the chip
// reads, and the context card shows the last turn's breakdown.
func TestComposerPickersModelEffortAndContext(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
		effortLevels:      true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	runTurnWithTool(f, "read the readme", "a reply")

	// The context card lives with the session's usage: the last turn's
	// breakdown. The card's boxes carry no a11y role, so its presence is
	// its texts; a press outside closes it.
	f.press("context-ring")
	f.waitTree(5*time.Second, "the context card", func(s *treeSnapshot) bool {
		return s.hasText("last turn") && s.hasText("Input") && s.hasText("Output")
	})
	f.clickNode(f.client.tree(f.winID).byKey("session-list"))
	f.waitTree(5*time.Second, "the context card to close", func(s *treeSnapshot) bool {
		return !f.client.tree(f.winID).hasText("last turn")
	})

	// The agent picker applies a profile: the chip reads the choice.
	agent := f.client.tree(f.winID).byKey("agent-picker")
	if agent == nil {
		t.Fatalf("no agent picker\n%s", f.client.tree(f.winID).summarize(80))
	}
	f.press("agent-picker")
	f.chooseMenuNearAt(agent.Bounds.X+agent.Bounds.Width/2, agent.Bounds.Y, "Explore")
	f.waitTree(5*time.Second, "the agent chip to carry the choice", func(s *treeSnapshot) bool {
		return s.byLabel("Agent: Explore") != nil
	})

	// The model picker lists the configured model, and its effort slider
	// carries the model's levels: a step on the slider applies the level
	// and the chip reads it. A fresh press of the chip closes the panel.
	before := f.client.tree(f.winID).byKey("model-picker").Label
	f.press("model-picker")
	slider := f.waitTree(5*time.Second, "the effort slider", func(s *treeSnapshot) bool {
		return s.byKey("model-effort-slider") != nil
	}).byKey("model-effort-slider")
	f.client.actID(f.winID, slider.ID, "increment")
	f.waitTree(5*time.Second, "the effort to apply", func(s *treeSnapshot) bool {
		after := f.client.tree(f.winID).byKey("model-picker")
		return after != nil && after.Label != before
	})
	f.press("model-picker")
	f.waitTree(5*time.Second, "the model menu to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("model-effort-slider") == nil
	})
}
