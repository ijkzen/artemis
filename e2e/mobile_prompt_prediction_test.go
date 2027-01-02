//go:build e2e

package e2e_test

import (
	"testing"
	"time"
)

// TestMobilePromptPredictionChipTapFillsDraft protects the mobile touch loop
// in a real phone-sized window: turn 1 never queries a model prediction, turn
// 2 shows the grey placeholder and a tappable suggestion chip, and tapping
// the chip fills the draft (caret usable) without sending, then disappears.
func TestMobilePromptPredictionChipTapFillsDraft(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Match: "mobile first prompt", Text: []string{"mobile reply one"}},
			{Match: "mobile second prompt", Text: []string{"mobile reply two"}},
		},
		workspaceFiles: map[string]string{"README.md": "# mobile prediction\n"},
	})
	mf.primary.api.createSession(mf.primary.workspace.ID, "Mobile Prediction Session")
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openSessionByTitle("Mobile Prediction Session")

	mf.sendPrompt("mobile first prompt")
	mf.waitTree(30*time.Second, "mobile turn 1 to finish", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("mobile reply one")
	})
	mf.settle()
	if got := mf.stub.predictionCallCount(); got != 0 {
		t.Fatalf("mobile prediction calls after turn 1 = %d, want 0", got)
	}

	mf.sendPrompt("mobile second prompt")
	mf.waitTree(30*time.Second, "mobile turn 2 to finish", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("mobile reply two")
	})
	chip := mf.waitTree(15*time.Second, "suggestion chip after turn 2", func(s *treeSnapshot) bool {
		ed := s.byRolePrefix("textField", composerInputPrefix)
		return s.byKey("prompt-suggestion-chip") != nil && ed != nil && ed.Placeholder == "run the tests again"
	}).byKey("prompt-suggestion-chip")

	mf.tapNode(chip)
	mf.waitTree(10*time.Second, "tapping chip to fill draft", func(s *treeSnapshot) bool {
		ed := s.byRolePrefix("textField", composerInputPrefix)
		return ed != nil && ed.Value == "run the tests again"
	})
	if got := mf.stub.consumed(); got != 2 {
		t.Fatalf("mobile chip tap sent a prompt: scripted consumed=%d, want 2", got)
	}
	mf.waitTree(5*time.Second, "chip hidden on non-empty draft", func(s *treeSnapshot) bool {
		return s.byKey("prompt-suggestion-chip") == nil
	})
}
