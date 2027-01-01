//go:build e2e

package e2e_test

import (
	"strings"
	"testing"
	"time"
)

// The approval dock drives the permission gate through the real window:
// the stub scripts tool calls the default rules make the daemon ask about
// (reading .env is a sensitive-file ask), and the test answers in the UI
// the way a user would.

// approvalAskAndOpen sends a prompt whose scripted turn calls read on the
// workspace's .env, and waits for the approval dock.
func approvalAskAndOpen(f *appFixture, prompt string) {
	f.t.Helper()
	f.waitComposer()
	f.typeComposer(prompt)
	f.press("primary-send")
	f.waitTree(15*time.Second, "the approval dock to appear", func(s *treeSnapshot) bool {
		return s.byKey("approval-options") != nil
	})
}

// chooseDockOption presses an option row up to twice: the first press
// selects, the second submits, and a preselected row submits at once.
func chooseDockOption(f *appFixture, key string) {
	f.t.Helper()
	f.press(key)
	if f.client.tree(f.winID).byKey(key) == nil {
		return // the press already submitted
	}
	f.press(key)
}

// TestApprovalAllowOnceRunsTheTool protects the approve-once path: the
// scripted read of .env raises the dock, Allow submits the once decision,
// the gate lets the tool run, and the turn completes with the tool's
// result feeding the model.
func TestApprovalAllowOnceRunsTheTool(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "read", Args: `{"path":".env"}`}}},
			{Text: []string{"the secret is yours"}},
		},
		workspaceFiles: map[string]string{
			".env":      "SECRET_TOKEN=e2e-token-value\n",
			"README.md": "# e2e workspace\n",
		},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))

	approvalAskAndOpen(f, "read the env file")

	// While a single ask is pending the dock itself is the pending surface
	// (pending-chip only appears beside it when more asks queue behind).
	tree := f.client.tree(f.winID)
	if tree.byKey("approval-options") == nil {
		t.Error("approval dock not visible while the approval is open")
	}

	// Allow is the preselected first option: one press submits.
	f.press("approval-option-0")

	// The tool runs and the next turn answers from its result. The idle
	// composer alone does not prove the turn ran: the execution paused on
	// an unanswered ask reads as idle too.
	f.waitTree(30*time.Second, "the turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("the secret is yours")
	})
	if !f.client.tree(f.winID).hasText("the secret is yours") {
		t.Error("the final reply never rendered")
	}
	if card := f.client.tree(f.winID).byKey("approval-options"); card != nil {
		t.Error("the approval dock stayed open after Allow")
	}

	// The tool result reached the model.
	for _, req := range f.stub.recorded() {
		if strings.Contains(strings.Join(req.ToolTexts, "\n"), "e2e-token-value") {
			return
		}
	}
	t.Error("no request carried the .env tool result")
}

// TestApprovalAlwaysAllowPersists protects the always decision: answering
// Always allow writes a saved rule, the tool runs, and a second identical
// ask passes without the dock ever showing again.
func TestApprovalAlwaysAllowPersists(t *testing.T) {
	t.Parallel()

	ask := stubTool{Name: "read", Args: `{"path":".env"}`}
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Tools: []stubTool{ask}},
			{Text: []string{"first answer"}},
			{Tools: []stubTool{ask}},
			{Text: []string{"second answer"}},
		},
		workspaceFiles: map[string]string{
			".env":      "SECRET_TOKEN=e2e-token-value\n",
			"README.md": "# e2e workspace\n",
		},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))

	approvalAskAndOpen(f, "read the env file")
	// Always allow is the second option: select, then submit.
	chooseDockOption(f, "approval-option-1")

	f.waitTree(30*time.Second, "the first turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("first answer")
	})
	if !f.client.tree(f.winID).hasText("first answer") {
		t.Error("the first reply never rendered")
	}

	// The saved rule landed.
	var saved struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := f.api.do("GET", "/api/v1/permissions/saved?workspaceID="+f.workspaceID, nil, &saved); err != nil {
		t.Fatalf("list saved rules: %v", err)
	}
	if len(saved.Items) != 1 {
		t.Fatalf("the Always answer saved %d rules, want 1", len(saved.Items))
	}

	// The second identical ask never shows the dock: the turn completes.
	f.waitComposer()
	f.typeComposer("read the env file again")
	f.press("primary-send")
	f.waitTree(20*time.Second, "the second turn to complete without a dock", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("second answer")
	})
	if card := f.client.tree(f.winID).byKey("approval-options"); card != nil {
		t.Error("the second ask showed the approval dock despite the saved rule")
	}
}

// TestApprovalDenyWithFeedbackReachesTheModel protects the deny path: a
// deny with a note fails the tool, the failure feeds back to the model,
// and the turn completes with the model's response to the denial.
func TestApprovalDenyWithFeedbackReachesTheModel(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "read", Args: `{"path":".env"}`}}},
			{Text: []string{"understood, not reading it"}},
		},
		workspaceFiles: map[string]string{
			".env":      "SECRET_TOKEN=e2e-token-value\n",
			"README.md": "# e2e workspace\n",
		},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))

	approvalAskAndOpen(f, "read the env file")

	// The keyboard flow the card itself hints: the digit 4 moves the
	// roving selection onto the feedback row, then the input takes the
	// typed note and the footer Confirm submits the deny.
	f.client.rawInput(f.winID, inputEvent{Type: "key", Key: "4"})
	f.waitTree(5*time.Second, "the feedback row to take the selection", func(s *treeSnapshot) bool {
		row := s.byKey("approval-feedback")
		return row != nil && row.has("checked")
	})
	feedback := "skip the env file, do not read it"
	// Click the note's input at its center: the click places the keyboard
	// focus and the caret, the way a user's click does.
	area := f.waitTree(5*time.Second, "the feedback input", func(s *treeSnapshot) bool {
		return s.byRolePrefix("textField", "Optional feedback") != nil
	}).byRolePrefix("textField", "Optional feedback")
	f.client.rawInput(f.winID, inputEvent{Type: "click",
		X: area.Bounds.X + area.Bounds.Width/2,
		Y: area.Bounds.Y + area.Bounds.Height/2,
	})
	// Type and submit in one batch: the caret's blink rebuilds frames in
	// between would hand the keyboard focus back to the selected row, so
	// the note and its Enter must land in the same focused moment.
	f.client.rawInput(f.winID,
		inputEvent{Type: "text", Text: feedback},
	)
	f.settle()

	// The footer's Confirm submits the selected feedback row; it is only
	// disabled while the bound note is still empty.
	confirm := f.waitTree(5*time.Second, "Confirm", func(s *treeSnapshot) bool {
		return s.byLabel("Confirm") != nil
	}).byLabel("Confirm")
	if confirm.Disabled() {
		t.Fatal("the Confirm button stayed disabled with the note typed")
	}
	f.pressNode(confirm)

	// The tool was denied; the model answers the denial. The paused-
	// execution hazard applies here as it does to the approvals.
	f.waitTree(30*time.Second, "the turn to complete after the deny", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("understood, not reading it")
	})
	if !f.client.tree(f.winID).hasText("understood, not reading it") {
		t.Error("the reply to the denial never rendered")
	}
	for _, req := range f.stub.recorded() {
		if strings.Contains(strings.Join(req.ToolTexts, " "), feedback) {
			return
		}
	}
	t.Error("the deny feedback never reached the model")
}

// TestApprovalKeyboardDigitsSubmit protects the keyboard flow: focusing
// the dock and pressing a digit submits that option directly.
func TestApprovalKeyboardDigitsSubmit(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "read", Args: `{"path":".env"}`}}},
			{Text: []string{"keyboard works"}},
		},
		workspaceFiles: map[string]string{
			".env":      "SECRET_TOKEN=e2e-token-value\n",
			"README.md": "# e2e workspace\n",
		},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))

	approvalAskAndOpen(f, "read the env file")

	// Put the keyboard focus on the first option row, then the digit 1
	// submits the once decision.
	if first := f.client.tree(f.winID).byKey("approval-option-0"); first != nil {
		f.client.actID(f.winID, first.ID, "focus")
	}
	f.client.rawInput(f.winID, inputEvent{Type: "key", Key: "1"})

	f.waitTree(30*time.Second, "the digit to submit and the turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("keyboard works")
	})
	if card := f.client.tree(f.winID).byKey("approval-options"); card != nil {
		t.Error("the approval dock stayed open after the digit submit")
	}
	if !f.client.tree(f.winID).hasText("keyboard works") {
		t.Error("the final reply never rendered")
	}
}

// TestQuestionDockAnswersThroughTheUI protects the question dock: a
// scripted question tool call raises the dock, picking an option answers
// the tool, and the turn completes with the tool's answer in hand.
func TestQuestionDockAnswersThroughTheUI(t *testing.T) {
	t.Parallel()

	ask := `{"questions":[{"header":"Ship","question":"Ship it now?","options":[{"label":"Yes, ship it"},{"label":"Not yet"}]}]}`
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "question", Args: ask}}},
			{Text: []string{"shipped on your word"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))

	f.waitComposer()
	f.typeComposer("ask me before shipping")
	f.press("primary-send")

	f.waitTree(15*time.Second, "the question dock to appear", func(s *treeSnapshot) bool {
		return s.byKey("question-card") != nil
	})

	// Click the first option; the dock closes once the answer submits.
	chooseDockOption(f, "question-option-0-0")
	f.waitTree(10*time.Second, "the question dock to close", func(s *treeSnapshot) bool {
		return s.byKey("question-card") == nil
	})

	// The idle composer alone does not prove the turn ran: the paused
	// execution an unanswered ask holds reads as idle too. The resumed
	// turn completed when the final reply rendered.
	f.waitTree(30*time.Second, "the turn to complete after the answer", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("shipped on your word")
	})
	if !f.client.tree(f.winID).hasText("shipped on your word") {
		t.Error("the final reply never rendered")
	}

	// The answer reached the model as the tool's result.
	for _, req := range f.stub.recorded() {
		if strings.Contains(strings.Join(req.ToolTexts, "\n"), "Yes, ship it") {
			return
		}
	}
	t.Error("the chosen answer never reached the model")
}
