//go:build e2e

package e2e_test

import (
	"strings"
	"testing"
	"time"
)

// TestMobileApprovalAllowOnceRunsTool protects approve-once on the phone:
// the non-dismissible approval sheet replaces the composer, Allow submits
// once, the tool runs, and the model's final reply feeds on its result.
func TestMobileApprovalAllowOnceRunsTool(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "read", Args: `{"path":".env"}`}}},
			{Text: []string{"the mobile secret is yours"}},
		},
		workspaceFiles: map[string]string{
			".env":      "SECRET_TOKEN=e2e-mobile-secret\n",
			"README.md": "# e2e workspace\n",
		},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("read the env file")
	mf.waitTree(15*time.Second, "the mobile approval card to open", func(s *treeSnapshot) bool {
		return s.byKey("approval-options") != nil && s.byRole("dialog", "Permission required") != nil &&
			s.hasText("Allow only this time") && s.hasText("Always allow") && s.hasText("Deny") &&
			!s.hasText("Use Tab / arrow keys")
	})
	if mf.client.tree(mf.winID).byRolePrefix("textField", "Message the agent") != nil {
		t.Error("composer stayed visible beside the modal approval card")
	}

	mf.press("approval-option-0")
	mf.waitTree(30*time.Second, "the turn to complete after Allow", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("the mobile secret is yours")
	})
	if mf.client.tree(mf.winID).byKey("approval-options") != nil {
		t.Error("approval sheet stayed open after Allow")
	}
	for _, req := range mf.stub.recorded() {
		if strings.Contains(strings.Join(req.ToolTexts, "\n"), "e2e-mobile-secret") {
			return
		}
	}
	t.Error("no request carried the .env tool result back to the model")
}

// TestMobileApprovalDenyWithFeedback reaches reject-with-note through the
// feedback input row and Confirm footer; the note reaches the model in the
// failed tool result and the card closes.
func TestMobileApprovalDenyWithFeedback(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "read", Args: `{"path":".env"}`}}},
			{Text: []string{"understood, not reading it on mobile"}},
		},
		workspaceFiles: map[string]string{
			".env":      "SECRET_TOKEN=e2e-mobile-secret\n",
			"README.md": "# e2e workspace\n",
		},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("read the env file")
	mf.waitTree(15*time.Second, "the mobile approval card to open", func(s *treeSnapshot) bool {
		return s.byKey("approval-options") != nil && s.byKey("approval-feedback") != nil
	})

	area := mf.waitTree(5*time.Second, "the feedback input", func(s *treeSnapshot) bool {
		return s.byRolePrefix("textField", "Optional feedback") != nil
	}).byRolePrefix("textField", "Optional feedback")
	// Tapping the input selects the feedback option row; setting its value
	// fills the note binding directly.
	// Tap the feedback option row's left radio zone (not the input center, which
	// focuses text without toggling the row) until the row is checked.
	for attempt := 0; attempt < 3; attempt++ {
		if r := mf.client.tree(mf.winID).byKey("approval-feedback"); r != nil && r.has("checked") {
			break
		}
		mf.tapAt(area.Bounds.X+24, area.Bounds.Y+area.Bounds.Height/2)
		mf.settle()
	}
	mf.client.actIDText(mf.winID, area.ID, "setValue", "skip the env file on mobile")
	mf.settle()

	confirm := mf.waitTree(5*time.Second, "an enabled Confirm button", func(s *treeSnapshot) bool {
		c := s.byLabel("Confirm")
		return c != nil && !c.Disabled() && s.byKey("approval-feedback") != nil && s.byKey("approval-feedback").has("checked")
	}).byLabel("Confirm")
	mf.pressNode(confirm)

	mf.waitTree(30*time.Second, "the turn to complete after the deny", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("understood, not reading it on mobile")
	})
	for _, req := range mf.stub.recorded() {
		if strings.Contains(strings.Join(req.ToolTexts, " "), "skip the env file on mobile") {
			return
		}
	}
	t.Error("the deny feedback never reached the model")
}

// TestMobileApprovalSheetNonDismissible checks scrim taps and Escape leave
// a pending permission ask open until it is actually decided.
func TestMobileApprovalSheetNonDismissible(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "read", Args: `{"path":".env"}`}}},
			{Text: []string{"finally read"}},
		},
		workspaceFiles: map[string]string{".env": "TOKEN=x\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("read env")
	mf.waitTree(15*time.Second, "the approval card", func(s *treeSnapshot) bool {
		return s.byKey("approval-options") != nil
	})

	mf.tapAt(5, 5)
	mf.pressEscape()
	mf.settle()
	s := mf.client.tree(mf.winID)
	if s.byKey("approval-options") == nil {
		t.Fatal("scrim tap or Escape dismissed the non-dismissible approval sheet")
	}
	mf.press("approval-option-0")
	mf.waitTree(30*time.Second, "the turn to complete after deciding", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("finally read")
	})
}

// TestMobileApprovalResolvedOnServerClosesCard answers the ask from
// another device through the real API and watches the phone's sheet close
// over SSE while the turn continues.
func TestMobileApprovalResolvedOnServerClosesCard(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "read", Args: `{"path":".env"}`}}},
			{Text: []string{"continued after remote approval"}},
		},
		workspaceFiles: map[string]string{".env": "SECRET_TOKEN=e2e-mobile-secret\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("read env remotely")
	mf.waitTree(15*time.Second, "the approval card", func(s *treeSnapshot) bool {
		return s.byKey("approval-options") != nil
	})

	sids := mf.sessionIDsList()
	if len(sids) != 1 {
		t.Fatalf("session IDs = %v, want one", sids)
	}
	sid := sids[0]
	var requestID string
	mf.waitTree(10*time.Second, "the pending permission over the API", func(s *treeSnapshot) bool {
		var list struct {
			Requests []struct {
				ID string `json:"id"`
			} `json:"requests"`
		}
		if err := mf.primary.api.do("GET", "/api/v1/sessions/"+sid+"/permissions", nil, &list); err != nil || len(list.Requests) == 0 {
			return false
		}
		requestID = list.Requests[0].ID
		return true
	})
	if err := mf.primary.api.do("POST", "/api/v1/sessions/"+sid+"/permissions/"+requestID+"/reply",
		map[string]any{"decision": "once"}, nil); err != nil {
		t.Fatalf("remote permission reply: %v", err)
	}
	mf.waitTree(10*time.Second, "the approval card to close over SSE", func(s *treeSnapshot) bool {
		return s.byKey("approval-options") == nil
	})
	mf.waitTree(20*time.Second, "the turn to finish after remote approval", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("continued after remote approval")
	})
}

const mobileQuestionArgs = `{"questions":[{"header":"Ship","question":"Ship it?","options":[{"label":"Ship it"},{"label":"Hold"}]}]}`

// TestMobileQuestionCardAnswersOnTap answers a single-select question by
// tapping an option once, with the reply reaching the model's tool result.
func TestMobileQuestionCardAnswersOnTap(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "question", Args: mobileQuestionArgs}}},
			{Text: []string{"mobile shipped it"}},
		},
		workspaceFiles: map[string]string{"README.md": "# q\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("ask whether to ship")
	mf.waitTree(15*time.Second, "the question card", func(s *treeSnapshot) bool {
		return s.byKey("question-options") != nil && s.byKey("question-option-0-0") != nil &&
			s.byRole("dialog", "Question") != nil && s.hasText("Ship it?")
	})
	// Neither a scrim tap nor Escape dismisses the pending ask.
	mf.tapAt(5, 5)
	mf.pressEscape()
	mf.settle()
	if mf.client.tree(mf.winID).byKey("question-options") == nil {
		t.Fatal("scrim tap or Escape dismissed the question card")
	}
	// Single-select taps submit directly; if the option only marked itself
	// chosen (entrance motion, already focused), Submit sends it.
	mf.pressNode(mf.client.tree(mf.winID).byKey("question-option-0-0"))
	mf.waitTreeOk(2*time.Second, func(s *treeSnapshot) bool {
		return s.byKey("question-options") == nil
	})
	if s := mf.client.tree(mf.winID); s.byKey("question-options") != nil {
		mf.pressLabel("Submit")
	}
	mf.waitTree(20*time.Second, "the answered question turn to finish", func(s *treeSnapshot) bool {
		return s.byKey("question-options") == nil && composerIdle(s) && s.hasText("mobile shipped it")
	})
	toolText := ""
	for _, req := range mf.stub.recorded() {
		toolText += "\n" + strings.Join(req.ToolTexts, "\n")
	}
	if !strings.Contains(toolText, "Ship it") {
		t.Errorf("question tool result = %q, want Ship it", toolText)
	}
}

// TestMobileQuestionCardSkipDismisses skips through the card's Dismiss
// button and returns the composer.
func TestMobileQuestionCardSkipDismisses(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "question", Args: mobileQuestionArgs}}},
			{Text: []string{"moved on after skip"}},
		},
		workspaceFiles: map[string]string{"README.md": "# q\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("ask then skip")
	mf.waitTree(15*time.Second, "the question card with Dismiss", func(s *treeSnapshot) bool {
		return s.byKey("question-options") != nil && s.byLabel("Dismiss") != nil
	})
	mf.pressLabel("Dismiss")
	// Bare question dismissal (no note) is OpenCode V2's control interrupt:
	// the card closes, the tool card records no answer, and the turn stops
	// instead of issuing another model call.
	mf.waitTree(20*time.Second, "the skipped question card to close and turn to settle", func(s *treeSnapshot) bool {
		return s.byKey("question-options") == nil && composerIdle(s) && s.hasText("No answer given")
	})
}

// TestMobileQuestionResolvedRemotelyClosesCard answers a pending question
// over the API from outside and watches the phone card close.
func TestMobileQuestionResolvedRemotelyClosesCard(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "question", Args: mobileQuestionArgs}}},
			{Text: []string{"remote answer worked"}},
		},
		workspaceFiles: map[string]string{"README.md": "# q\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("ask remotely")
	mf.waitTree(15*time.Second, "the question card", func(s *treeSnapshot) bool {
		return s.byKey("question-options") != nil
	})

	sids := mf.sessionIDsList()
	sid := sids[0]
	var qid string
	mf.waitTree(10*time.Second, "the pending question over the API", func(s *treeSnapshot) bool {
		var list struct {
			Questions []struct {
				ID string `json:"id"`
			} `json:"questions"`
		}
		if err := mf.primary.api.do("GET", "/api/v1/sessions/"+sid+"/questions", nil, &list); err != nil || len(list.Questions) == 0 {
			return false
		}
		qid = list.Questions[0].ID
		return true
	})
	if err := mf.primary.api.do("POST", "/api/v1/sessions/"+sid+"/questions/"+qid+"/reply",
		map[string]any{"answers": [][]string{{"Ship it"}}, "dismissed": false}, nil); err != nil {
		t.Fatalf("remote question reply: %v", err)
	}
	mf.waitTree(20*time.Second, "the question card to close and turn to finish", func(s *treeSnapshot) bool {
		return s.byKey("question-options") == nil && composerIdle(s) && s.hasText("remote answer worked")
	})
}

// TestMobileFailureBannerDetailsCopyDismissAndRecover fails one turn with
// a 400, opens details, copies the failure text, dismisses the banner and
// recovers on a follow-up prompt.
func TestMobileFailureBannerDetailsCopyDismissAndRecover(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Status: 400, Err: "bad mobile prompt rejected"},
			{Text: []string{"recovered mobile reply"}},
		},
		workspaceFiles: map[string]string{"README.md": "# fail\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("break once on mobile")
	mf.waitTree(25*time.Second, "the mobile failure banner", func(s *treeSnapshot) bool {
		return s.byKey("session-failure-dismiss") != nil
	})

	mf.press("session-failure-details")
	mf.waitTree(5*time.Second, "the failure details dialog", func(s *treeSnapshot) bool {
		return s.hasText("Failure details")
	})
	mf.pressLabel("Close")
	mf.waitTree(5*time.Second, "the failure details dialog to close", func(s *treeSnapshot) bool {
		return !s.hasText("Failure details")
	})

	clipboardMu.Lock()
	mf.press("session-failure-copy")
	copied := pbpaste(t)
	clipboardMu.Unlock()
	if !strings.Contains(copied, "bad mobile prompt rejected") {
		t.Errorf("failure copy clipboard = %q, want the failure message", copied)
	}

	mf.press("session-failure-dismiss")
	mf.waitTree(5*time.Second, "the failure banner to dismiss", func(s *treeSnapshot) bool {
		return s.byKey("session-failure-dismiss") == nil
	})
	mf.typeComposer("try again now on mobile")
	mf.press("primary-send")
	if !mf.waitTreeOk(2*time.Second, func(s *treeSnapshot) bool {
		return s.hasText("recovered mobile reply")
	}) {
		if s := mf.client.tree(mf.winID); s.byKey("queue-resume") != nil {
			mf.press("queue-resume")
		}
	}
	mf.waitTree(20*time.Second, "the follow-up recovery reply", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("recovered mobile reply")
	})
}

// TestMobileFailureConfigGapHidesRawDetails protects the phone's
// configuration-gap failure branch: no model available explains itself
// without offering raw details or copy.
func TestMobileFailureConfigGapHidesRawDetails(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		config:         `{"model":"no-such-provider/no-such-model"}`,
		workspaceFiles: map[string]string{"README.md": "# no provider\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("try without a model")
	mf.waitTree(25*time.Second, "the configuration-gap failure banner", func(s *treeSnapshot) bool {
		return s.byKey("session-failure-dismiss") != nil
	})
	s := mf.client.tree(mf.winID)
	if s.byKey("session-failure-details") != nil || s.byKey("session-failure-copy") != nil {
		t.Error("config-gap failure banner offered raw details/copy")
	}
	mf.press("session-failure-dismiss")
	mf.waitTree(5*time.Second, "the config-gap banner to dismiss", func(s *treeSnapshot) bool {
		return s.byKey("session-failure-dismiss") == nil
	})
}
