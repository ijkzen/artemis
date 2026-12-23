package mobileui

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// wireQuestionSessionSync is the fixture session's sync read carrying one
// pending question ask: a single-select prompt with two options and the
// free-text row the card always offers.
func wireQuestionSessionSync() string {
	question := `"questions":[{"id":"que_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"` + wireSession + `",` +
		`"workspaceID":"` + wireWorkspace + `","callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",` +
		`"messageID":"` + wireUserMsg + `",` +
		`"questions":[{"header":"Deploy","question":"Ship to staging now?",` +
		`"options":[{"label":"Ship it","description":"deploy now"},{"label":"Hold"}],"multiple":false}],` +
		`"createdAt":6}]`
	return strings.Replace(wireSessionSync(), `"questions": []`, question, 1)
}

// TestMobileQuestionCardHandledElsewhere protects the lost-race notice: a
// reply that finds the ask already answered settles silently on the server
// side, removes the ask, and names the winner's decision in the notice.
func TestMobileQuestionCardHandledElsewhere(t *testing.T) {
	h := newMobileHarnessSync(t, wireQuestionSessionSync(), "")
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Submit") },
		"the question card to show")

	h.fake.setRoute("POST",
		"/api/v1/sessions/"+wireSession+"/questions/que_0192f3a0-7b1c-7d2e-8f3a-123456789abc/reply",
		409, `{"error":{"type":"api","code":"already_replied","message":"already answered","status":409,"details":{"decision":"Ship it","actor":"dev_other"}}}`)
	if err := h.tt.Click("Ship it"); err != nil {
		t.Fatalf("tap Ship it: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return !h.tt.HasText("Submit") },
		"the card to close after the lost race")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		return h.tt.HasText(`Handled on another device — Ship it`)
	}, "the handled notice to name the winner")
}
