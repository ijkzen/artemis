//go:build e2e

package e2e_test

import (
	"strings"
	"testing"
	"time"
)

// TestApprovalResolvedOnAnotherClientDismissesDock protects cross-client
// approval convergence over the live event stream: a tool ask opens the
// dock, another device replies to it through the API, and the local dock
// dismisses with the handled-on-another-device notice while the turn
// continues and completes.
func TestApprovalResolvedOnAnotherClientDismissesDock(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "read", Args: `{"path":".env"}`}}},
			{Text: []string{"continued after remote approval"}},
		},
		workspaceFiles: map[string]string{
			".env":      "SECRET_TOKEN=e2e-token-value\n",
			"README.md": "# e2e workspace\n",
		},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	approvalAskAndOpen(f, "read env with remote answer")

	sids := f.sessionIDs()
	if len(sids) != 1 {
		t.Fatalf("session IDs = %v, want one session", sids)
	}
	sid := sids[0]
	var requestID string
	f.waitTree(10*time.Second, "the pending permission request over the API", func(s *treeSnapshot) bool {
		var list struct {
			Requests []struct {
				ID string `json:"id"`
			} `json:"requests"`
		}
		if err := f.api.do("GET", "/api/v1/sessions/"+sid+"/permissions", nil, &list); err != nil || len(list.Requests) == 0 {
			return false
		}
		requestID = list.Requests[0].ID
		return true
	})

	if err := f.api.do("POST", "/api/v1/sessions/"+sid+"/permissions/"+requestID+"/reply",
		map[string]any{"decision": "once"}, nil); err != nil {
		t.Fatalf("answer permission from another device: %v", err)
	}
	f.waitTree(10*time.Second, "the dock to dismiss with a handled-elsewhere notice", func(s *treeSnapshot) bool {
		return s.byKey("approval-options") == nil && s.hasText("another device")
	})
	f.waitTree(20*time.Second, "the turn to finish after the remote approval", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("continued after remote approval")
	})
}

// TestQuestionDockMultiSelectAndFreeTextAcrossPages protects the full
// question answer wire contract: a two-question call pages from a
// multi-select question (toggling two options without auto-advancing) to
// a free-text Other answer and Submit, and the tool result fed back to the
// model carries both answers in order.
func TestQuestionDockMultiSelectAndFreeTextAcrossPages(t *testing.T) {
	t.Parallel()

	ask := `{"questions":[` +
		`{"header":"Targets","question":"Which targets?","multiple":true,"options":[{"label":"macOS"},{"label":"Linux"},{"label":"Windows"}]},` +
		`{"header":"Note","question":"Any note?","options":[{"label":"Default"}]}` +
		`]}`
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "question", Args: ask}}},
			{Text: []string{"answered both"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.typeComposer("ask several things")
	f.press("primary-send")

	f.waitTree(15*time.Second, "the multi-question card", func(s *treeSnapshot) bool {
		return s.byKey("question-card") != nil && s.byKey("question-option-0-2") != nil
	})
	f.press("question-option-0-0")
	f.press("question-option-0-2")
	f.waitTree(5*time.Second, "options 0 and 2 selected, 1 not selected", func(s *treeSnapshot) bool {
		a, b, c := s.byKey("question-option-0-0"), s.byKey("question-option-0-1"), s.byKey("question-option-0-2")
		return a != nil && b != nil && c != nil && a.has("checked") && !b.has("checked") && c.has("checked")
	})

	f.pressLabel("Continue")
	f.waitTree(5*time.Second, "page 2 of the question card", func(s *treeSnapshot) bool {
		return s.hasText("Any note?") && s.byKey("question-option-1-0") != nil
	})
	otherInput := f.client.tree(f.winID).find(func(n *treeNode) bool {
		return n.Role == "textField" && n.Label == "Your own answer"
	})
	if otherInput == nil {
		t.Fatalf("no free-text Other input on page 2\n%s", f.client.tree(f.winID).summarize(80))
	}
	f.client.actIDText(f.winID, otherInput.ID, "setValue", "Custom free note")
	f.settle()
	f.pressLabel("Submit")

	f.waitTree(20*time.Second, "the question turn to complete", func(s *treeSnapshot) bool {
		return s.byKey("question-card") == nil && composerIdle(s) && s.hasText("answered both")
	})
	toolText := ""
	for _, req := range f.stub.recorded() {
		toolText += "\n" + strings.Join(req.ToolTexts, "\n")
	}
	if !strings.Contains(toolText, "macOS, Windows") || !strings.Contains(toolText, "Custom free note") {
		t.Errorf("question tool result = %q, want multi-select order and free-text note", toolText)
	}
}
