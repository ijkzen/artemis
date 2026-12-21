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

// TestMobileQuestionCardRendersTheAsk protects the question dock's parity
// with the approval dock: the shared question card takes the composer's
// slot while the ask waits, it is never dismissed by a tap, and the
// composer stays hidden.
func TestMobileQuestionCardRendersTheAsk(t *testing.T) {
	h := newMobileHarnessSync(t, wireQuestionSessionSync(), "")
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Submit") },
		"the question card to show")

	for _, want := range []string{"Deploy", "Ship to staging now?", "Ship it", "Hold"} {
		if !h.tt.HasText(want) {
			t.Errorf("the card is missing %q: %q", want, h.tt.Texts())
		}
	}
	// The keyboard hint names desktop keys, so the touch card leaves it out.
	if h.tt.HasText("Use Tab / arrow keys") {
		t.Errorf("the touch card carries the desktop keyboard hint: %q", h.tt.Texts())
	}
	if h.tt.HasText("Message the agent…") {
		t.Errorf("the composer still shows beside the card: %q", h.tt.Texts())
	}
	// A tap on the card dismisses nothing: the ask stays until it is
	// answered or skipped.
	if err := h.tt.Click("Ship to staging now?"); err != nil {
		t.Fatalf("tap the card: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("Submit") {
		t.Errorf("a tap dismissed the card")
	}
	// The ask rides the shared bottom sheet: a dialog labelled by its
	// title, and never dismissible — neither a scrim tap nor the back key
	// closes it.
	if _, ok := h.tt.AccessByRole(ui.RoleDialog, "Question"); !ok {
		t.Fatalf("the question is not a dialog labelled by its title: %q", h.tt.Texts())
	}
	h.tt.ClickAt(5, 5)
	h.tt.Frame()
	overlaySettle(h.tt)
	if !h.tt.HasText("Submit") {
		t.Fatalf("a scrim tap dismissed the question sheet: %q", h.tt.Texts())
	}
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if !h.tt.HasText("Submit") {
		t.Fatalf("the back key dismissed the question sheet: %q", h.tt.Texts())
	}
}

// TestMobileQuestionCardAnswers protects the answer path: choosing the
// single-select option submits the assembled answers, the card closes, and
// the composer returns to its slot.
func TestMobileQuestionCardAnswers(t *testing.T) {
	h := newMobileHarnessSync(t, wireQuestionSessionSync(), "")
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Submit") },
		"the question card to show")

	if err := h.tt.Click("Ship it"); err != nil {
		t.Fatalf("tap Ship it: %v", err)
	}
	body := awaitReply(t, h, 1, "the answer to reach the server")
	if !strings.Contains(body, `"answers":[["Ship it"]]`) {
		t.Errorf("the answer lost its choice: %s", body)
	}
	if strings.Contains(body, `"dismissed":true`) {
		t.Errorf("the answer rode a dismiss: %s", body)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return !h.tt.HasText("Submit") },
		"the card to close after the answer")
	awaitApproval(t, h, func(tt *ui.Tester) bool { return h.tt.HasText("Message the agent…") },
		"the composer to return")
}

// TestMobileQuestionCardSkips protects the skip path: the dismiss action
// sends the skip with its note, and the card closes.
func TestMobileQuestionCardSkips(t *testing.T) {
	h := newMobileHarnessSync(t, wireQuestionSessionSync(), "")
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Dismiss") },
		"the question card to show")

	if err := h.tt.Click("Dismiss"); err != nil {
		t.Fatalf("tap Dismiss: %v", err)
	}
	body := awaitReply(t, h, 1, "the skip to reach the server")
	if !strings.Contains(body, `"dismissed":true`) {
		t.Errorf("the skip lost its flag: %s", body)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return !h.tt.HasText("Dismiss") },
		"the card to close after the skip")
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
