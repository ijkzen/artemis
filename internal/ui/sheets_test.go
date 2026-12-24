package ui

import (
	"fmt"
	"net/http"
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

// wireEditApproval is one pending edit of a tracked file: the file chip,
// its change counts, and the patch the expanded card shows.
func wireEditApproval() string {
	return fmt.Sprintf(`{"requests":[{
	  "id":%q,"sessionID":%q,"workspaceID":%q,"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
	  "tool":"edit","action":"edit",
	  "resources":[{"action":"edit","resource":"main.go","effect":"ask","patterns":["main.go"]}],
	  "required":false,"reason":"default","createdAt":5,
	  "metadata":{"path":"main.go","kind":"file","files":[{"file":"main.go","status":"modified",
	    "additions":2,"deletions":1,
	    "patch":"--- main.go\n+++ main.go\n@@ -1,3 +1,4 @@\n package main\n-fmt.Println(\"hi\")\n+fmt.Println(\"hello\")\n+// new line\n"}]}}]}`,
		wireAskID, wireSession, wireWorkspace)
}

// awaitSheetOrNotice frames until want holds, for a card to appear after
// an event or a reply.
func awaitSheetOrNotice(t *testing.T, h *desktopHarness, want func(*ui.Tester) bool, describe string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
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

// awaitReplyPost frames until the reply reached the fake, and returns its
// body.
func awaitReplyPost(t *testing.T, h *desktopHarness, want int, describe string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/reply") < want {
		if time.Now().After(deadline) {
			t.Fatalf("never %s: %d posts", describe, h.fake.postHits("/reply"))
		}
		time.Sleep(5 * time.Millisecond)
	}
	return h.fake.lastPost("/reply")
}

// The approval dock shows the ask as the reference's card does: the
// permission title and reason, the command behind its $ prompt, the three
// numbered options with their descriptions, the deny-feedback row, and the
// hint-and-confirm footer. The composer and the pending chip hold back
// while it shows.
func TestShellApprovalDockRendersTheAsk(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	tt := h.tt
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow") },
		"the approval dock to show")

	for _, want := range []string{
		"Permission required", "The scanner could not reduce the compound command.",
		"$ git status && rm -rf /tmp/keep",
		"Always allow", "Do not ask again for the same command",
		"Deny", "Reject it for now",
		"Use Tab / arrow keys to choose, then press Enter to confirm", "Confirm",
	} {
		if !tt.HasText(want) {
			t.Errorf("the dock is missing %q: %q", want, tt.Texts())
		}
	}
	// The composer and the pending chip hold back: the dock is the pending
	// indicator, exactly as the reference hides its composer.
	if tt.HasText("Describe the task you want Artemis to complete…") {
		t.Errorf("the composer still shows beside the dock: %q", tt.Texts())
	}

	// The first click selects the Always row, the second submits it: the
	// reference's two-step click.
	if err := tt.Click("Always allow"); err != nil {
		t.Fatalf("click Always allow: %v", err)
	}
	tt.Frame()
	if hits := h.fake.postHits("/reply"); hits != 0 {
		t.Fatalf("the first click already replied: %d posts", hits)
	}
	if err := tt.Click("Always allow"); err != nil {
		t.Fatalf("click Always allow again: %v", err)
	}
	body := awaitReplyPost(t, h, 1, "the always reply to reach the server")
	if !strings.Contains(body, `"decision":"always"`) {
		t.Errorf("the always reply lost its decision: %s", body)
	}
}

// The Allow row is selected and focused from the start, so one click or
// Enter replies once, and the dock vanishes without a notice: this
// client's own reply is not handled elsewhere.
func TestShellApprovalDockAllowRepliesOnce(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow") },
		"the approval dock to show")

	if err := h.tt.Click("Allow"); err != nil {
		t.Fatalf("click Allow: %v", err)
	}
	body := awaitReplyPost(t, h, 1, "the once reply to reach the server")
	if !strings.Contains(body, `"decision":"once"`) {
		t.Errorf("the once reply lost its decision: %s", body)
	}
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return !h.tt.HasText("Confirm") },
		"the dock to dismiss after the reply")
	if h.tt.HasText("another device") {
		t.Errorf("our own reply shows the handled-elsewhere notice: %q", h.tt.Texts())
	}
	// The composer comes back with its slot.
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool {
		return h.tt.HasText("Message the agent…")
	}, "the composer to return")
}

// Enter confirms the selected row, the number keys submit their own
// option, and digit four moves into the feedback row instead of
// submitting; the reference's keyboard model.
func TestShellApprovalDockKeyboard(t *testing.T) {
	// Enter on the focused first row replies once.
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the approval dock to show")
	h.tt.Key(0, ui.KeyEnter)
	body := awaitReplyPost(t, h, 1, "the Enter reply to reach the server")
	if !strings.Contains(body, `"decision":"once"`) {
		t.Errorf("the Enter reply lost its decision: %s", body)
	}
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return !h.tt.HasText("Confirm") },
		"the dock to dismiss after the reply")

	// Arrow down selects Always, then Enter submits it.
	h = newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the second approval dock to show")
	h.tt.Key(0, ui.KeyDown)
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEnter)
	body = awaitReplyPost(t, h, 1, "the arrowed reply to reach the server")
	if !strings.Contains(body, `"decision":"always"`) {
		t.Errorf("the arrowed reply lost its decision: %s", body)
	}

	// Digit 2 submits Always without touching the selection.
	h = newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the third approval dock to show")
	h.tt.Key(0, ui.Key2)
	body = awaitReplyPost(t, h, 1, "the digit reply to reach the server")
	if !strings.Contains(body, `"decision":"always"`) {
		t.Errorf("the digit reply lost its decision: %s", body)
	}
}

// Digit three denies, and digit four focuses the feedback row: what is
// typed there leaves as the deny's message, the way the reference's
// feedback row does. Escape never closes the dock.
func TestShellApprovalDockDenyCarriesTheFeedback(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the approval dock to show")

	// Escape closes nothing: the ask stays until it is decided.
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if !h.tt.HasText("Permission required") {
		t.Fatalf("escape dismissed the dock")
	}

	// Digit four moves into the feedback row; what is typed there leaves as
	// the deny's message.
	h.tt.Key(0, ui.Key4)
	h.tt.Frame()
	if err := h.tt.Click("Optional feedback for the model when denying"); err != nil {
		t.Fatalf("focus the feedback input: %v", err)
	}
	h.tt.Type("not while it deletes files")
	h.tt.Key(0, ui.KeyEnter)
	body := awaitReplyPost(t, h, 1, "the deny reply to reach the server")
	if !strings.Contains(body, `"decision":"reject"`) || !strings.Contains(body, "not while it deletes files") {
		t.Errorf("the deny reply lost its decision or feedback: %s", body)
	}
}

// Always is disabled only when the server would refuse it: a required ask
// or one it already refused. A patternless ask keeps Always — the server
// tolerates a reply whose patternless resources contribute nothing. A
// disabled row still selects, but no click, key, or confirm sends it.
func TestShellApprovalDockAlwaysGating(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(true), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Always allow") },
		"the required ask's dock to show")
	if !h.tt.HasText("Always is unavailable for required asks") {
		t.Errorf("the disabled row lost its reason: %q", h.tt.Texts())
	}
	// Clicking it selects but never submits.
	if err := h.tt.Click("Always allow"); err != nil {
		t.Fatalf("click Always allow: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Always allow"); err != nil {
		t.Fatalf("click Always allow again: %v", err)
	}
	h.tt.Key(0, ui.Key2)
	h.tt.Frame()
	if hits := h.fake.postHits("/reply"); hits != 0 {
		t.Fatalf("a required ask's Always replied: %d posts", hits)
	}

	// Not required, and the unanalyzable command carries no pattern: still
	// available, with the unanalyzable reason naming the why.
	h = newDesktopHarnessFull(t, wireSessionSync(), wireApprovalNoPattern(), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Always allow") },
		"the pattern-less ask's dock to show")
	if !h.tt.HasText("This command could not be analyzed") {
		t.Errorf("the unanalyzable reason is missing: %q", h.tt.Texts())
	}

	// Deterministic pattern: available, and choosing it replies always.
	h = newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Always allow") },
		"the ask's dock to show")
	if err := h.tt.Click("Always allow"); err != nil {
		t.Fatalf("click Always allow: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Always allow"); err != nil {
		t.Fatalf("click Always allow again: %v", err)
	}
	body := awaitReplyPost(t, h, 1, "the always reply to reach the server")
	if !strings.Contains(body, `"decision":"always"`) {
		t.Errorf("the always reply lost its decision: %s", body)
	}
}

// A failed reply leaves the ask pending and shows the retry line; a fresh
// attempt clears it.
func TestShellApprovalDockShowsTheRetryLine(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the approval dock to show")
	h.fake.setRoute("POST", "/api/v1/sessions/"+wireSession+"/permissions/"+wireAskID+"/reply",
		http.StatusInternalServerError, `{"error":{"type":"internal","code":"boom","message":"broken"}}`)

	if err := h.tt.Click("Allow"); err != nil {
		t.Fatalf("click Allow: %v", err)
	}
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("Approval did not complete. Please retry.")
	}, "the retry line to show")
	if !h.tt.HasText("Confirm") {
		t.Errorf("the failed reply dismissed the dock")
	}

	// A fresh attempt clears the line when the reply lands.
	h.fake.setRoute("POST", "/api/v1/sessions/"+wireSession+"/permissions/"+wireAskID+"/reply",
		http.StatusOK, fmt.Sprintf(`{"requestID":%q,"sessionID":%q,"decision":"once","actor":"local","at":11}`,
			wireAskID, wireSession))
	if err := h.tt.Click("Allow"); err != nil {
		t.Fatalf("click Allow again: %v", err)
	}
	body := awaitReplyPost(t, h, 2, "the retried reply to reach the server")
	if !strings.Contains(body, `"decision":"once"`) {
		t.Errorf("the retried reply lost its decision: %s", body)
	}
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return !h.tt.HasText("Confirm") },
		"the dock to dismiss after the retry")
}

// Two waiting approvals show one at a time: the oldest, then the next once
// the first leaves pending. The card carries no queue count.
func TestShellApprovalDockShowsOneAskAtATime(t *testing.T) {
	first := fmt.Sprintf(`{"requests":[{
	  "id":%q,"sessionID":%q,"workspaceID":%q,"toolCallID":"call_a","tool":"shell","action":"shell",
	  "resources":[{"action":"shell","resource":"go test ./...","effect":"ask"}],
	  "required":false,"reason":"default","createdAt":5}]}`, wireAskID, wireSession, wireWorkspace)
	second := fmt.Sprintf(`{"requests":[
	  {"id":%q,"sessionID":%q,"workspaceID":%q,"toolCallID":"call_b","tool":"shell","action":"shell",
	   "resources":[{"action":"shell","resource":"make check","effect":"ask"}],
	   "required":false,"reason":"default","createdAt":6},
	  {"id":%q,"sessionID":%q,"workspaceID":%q,"toolCallID":"call_a","tool":"shell","action":"shell",
	   "resources":[{"action":"shell","resource":"go test ./...","effect":"ask"}],
	   "required":false,"reason":"default","createdAt":5}]}`,
		"per_0192f3a1-7b1c-7d2e-8f3a-123456789abc", wireSession, wireWorkspace,
		wireAskID, wireSession, wireWorkspace)
	h := newDesktopHarnessFull(t, wireSessionSync(), first, "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("$ go test ./...") },
		"the first dock to show")
	if h.tt.HasText("1 of 2") {
		t.Errorf("the card still carries a queue count: %q", h.tt.Texts())
	}

	// The next ask replaces the answered one without a count.
	h = newDesktopHarnessFull(t, wireSessionSync(), second, "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("$ go test ./...") },
		"the oldest ask's dock to show")
	h.fake.publish(wireEnvelope("permission.replied", wireSession, fmt.Sprintf(
		`{"requestID":%q,"sessionID":%q,"decision":"once","at":9}`, wireAskID, wireSession)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("$ make check") },
		"the next ask's dock to show")
}

// The edit ask previews its file chip and change counts, and expands into
// the diff the reference caps at 240.
func TestShellApprovalDockShowsTheEditDiff(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireEditApproval(), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow") },
		"the edit dock to show")
	for _, want := range []string{"main.go", "+2", "−1"} {
		if !h.tt.HasText(want) {
			t.Errorf("the edit summary is missing %q: %q", want, h.tt.Texts())
		}
	}
	if h.tt.HasText("fmt.Println(\"hello\")") {
		t.Errorf("the diff shows while collapsed")
	}
	// The dock's expand trigger is the Awaiting-approval button; the sidebar
	// row's pending pill shares the words but is a status marker, not a
	// button, so the role picks the trigger out of the two.
	dock, ok := h.tt.AccessByRole(ui.RoleButton, "Awaiting approval")
	if !ok {
		t.Fatalf("the edit dock's expand trigger is missing: %q", h.tt.Texts())
	}
	h.tt.ClickAt(dock.Bounds.X+dock.Bounds.W/2, dock.Bounds.Y+dock.Bounds.H/2)
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool {
		return h.tt.HasText(`fmt.Println("hello")`)
	}, "the diff to expand")
}

// The external-directory ask shows the directory behind its localized
// reason.
func TestShellApprovalDockShowsTheExternalTarget(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireExternalApproval(), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow") },
		"the external ask's dock to show")
	for _, want := range []string{"/var/log/*", "This reaches outside the workspace"} {
		if !h.tt.HasText(want) {
			t.Errorf("the external ask is missing %q: %q", want, h.tt.Texts())
		}
	}
}

// A resolution another device made dismisses the dock with the
// handled-on-another-device notice.
func TestShellApprovalDockAutoDismissesWithTheHandledElsewhereNotice(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Allow") },
		"the approval dock to show")

	h.fake.publish(wireEnvelope("permission.replied", wireSession, fmt.Sprintf(
		`{"requestID":%q,"sessionID":%q,"decision":"reject","actor":"dev_2","at":9}`,
		wireAskID, wireSession)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool {
		return !tt.HasText("Confirm") && tt.HasText("another device")
	}, "the notice to replace the dock")
	if !h.tt.HasText("reject") {
		t.Errorf("the notice lost the winning decision: %q", h.tt.Texts())
	}
}

// A pending question shows the dock card: a single choice submits on the
// spot, the free text answers alone, and Submit sends an empty answer —
// the reference lets the user continue without choosing.
func TestShellQuestionDockAnswersOptionsAndFreeText(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":5,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[`+
			`{"label":"Ship it"},{"label":"Hold"}],"multiple":false}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the question dock to show")

	if !h.tt.HasText("Deploy") || !h.tt.HasText("Ship it") || !h.tt.HasText("Hold") {
		t.Errorf("the question card is missing its parts: %q", h.tt.Texts())
	}
	// A single choice commits without a confirm round-trip, as the
	// reference's click does.
	if err := h.tt.Click("Ship it"); err != nil {
		t.Fatalf("choose the option: %v", err)
	}
	awaitReplyPost(t, h, 1, "the reply to reach the server")
	if body := h.fake.lastPost("/reply"); !strings.Contains(body, `"answers":[["Ship it"]]`) {
		t.Errorf("the answer lost the choice: %s", body)
	}

	// The free-text row answers alone.
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a1-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a1-7b1c-7d2e-8f3a-123456789abc","createdAt":6,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it"}],"multiple":false}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the next question dock to show")
	if err := h.tt.Click("Your own answer"); err != nil {
		t.Fatalf("focus the free text: %v", err)
	}
	h.tt.Type("tomorrow, after the demo")
	if err := h.tt.Click("Submit"); err != nil {
		t.Fatalf("click Submit: %v", err)
	}
	awaitReplyPost(t, h, 2, "the second reply to reach the server")
	if body := h.fake.lastPost("/reply"); !strings.Contains(body, "tomorrow, after the demo") {
		t.Errorf("the answer lost the free text: %s", body)
	}

	// Submit with nothing chosen sends an empty answer, the way the
	// reference lets a card through without one.
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a2-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a2-7b1c-7d2e-8f3a-123456789abc","createdAt":7,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it"}],"multiple":false}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the third question dock to show")
	if err := h.tt.Click("Submit"); err != nil {
		t.Fatalf("click Submit: %v", err)
	}
	awaitReplyPost(t, h, 3, "the third reply to reach the server")
	if body := h.fake.lastPost("/reply"); !strings.Contains(body, `"answers":[[]]`) {
		t.Errorf("the empty submit did not stay empty: %s", body)
	}
}

// A multi-select waits for its confirm: a click or Space toggles only, and
// Enter or Submit sends the toggled set.
func TestShellQuestionDockMultiSelectConfirms(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":5,"questions":[`+
			`{"header":"Deploy","question":"What ships?","options":[`+
			`{"label":"Pick A"},{"label":"Pick B"}],"multiple":true}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("What ships?") },
		"the question dock to show")

	if err := h.tt.Click("Pick A"); err != nil {
		t.Fatalf("toggle the option: %v", err)
	}
	h.tt.Frame()
	if h.fake.postHits("/reply") != 0 {
		t.Fatalf("a multi-select click submitted on its own")
	}
	if err := h.tt.Click("Submit"); err != nil {
		t.Fatalf("click Submit: %v", err)
	}
	awaitReplyPost(t, h, 1, "the reply to reach the server")
	if body := h.fake.lastPost("/reply"); !strings.Contains(body, `"answers":[["Pick A"]]`) {
		t.Errorf("the confirm lost the toggle: %s", body)
	}

	// Space toggles the marked row and Enter confirms it.
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a1-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a1-7b1c-7d2e-8f3a-123456789abc","createdAt":6,"questions":[`+
			`{"header":"Deploy","question":"What ships?","options":[`+
			`{"label":"Pick A"},{"label":"Pick B"}],"multiple":true}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("What ships?") },
		"the next question dock to show")
	h.tt.Key(0, ui.KeyDown)
	h.tt.Frame()
	h.tt.Key(0, ui.KeySpace)
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEnter)
	awaitReplyPost(t, h, 2, "the second reply to reach the server")
	if body := h.fake.lastPost("/reply"); !strings.Contains(body, `"answers":[["Pick A"]]`) {
		t.Errorf("the keyboard confirm lost the toggle: %s", body)
	}
}

// The card's keyboard follows the reference's: arrows move the mark over
// the rows, Space picks a single choice and submits it, and there are no
// digit shortcuts.
func TestShellQuestionDockKeyboard(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":5,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[`+
			`{"label":"Ship it"},{"label":"Hold"}],"multiple":false}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the question dock to show")

	h.tt.Key(0, ui.KeyDown)
	h.tt.Frame()
	h.tt.Key(0, ui.KeySpace)
	awaitReplyPost(t, h, 1, "the reply to reach the server")
	if body := h.fake.lastPost("/reply"); !strings.Contains(body, `"answers":[["Ship it"]]`) {
		t.Errorf("the space pick lost the first option: %s", body)
	}

	// A digit does nothing: the reference's desktop card has no number
	// shortcuts.
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a1-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a1-7b1c-7d2e-8f3a-123456789abc","createdAt":6,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it"}],"multiple":false}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the next question dock to show")
	h.tt.Key(0, ui.Key1)
	h.tt.Frame()
	h.tt.Key(0, ui.Key2)
	h.tt.Frame()
	if h.fake.postHits("/reply") != 1 {
		t.Fatalf("a digit key submitted the ask")
	}

	// Escape at the first prompt dismisses the ask.
	h.tt.Key(0, ui.KeyEscape)
	awaitReplyPost(t, h, 2, "the second reply to reach the server")
	if body := h.fake.lastPost("/reply"); !strings.Contains(body, `"dismissed":true`) {
		t.Errorf("the escape lost its dismissal: %s", body)
	}
}

// More than one prompt paginates: the card shows one prompt at a time,
// Continue advances, Submit on the last sends every prompt's answer
// index-aligned, and Escape steps back before it dismisses.
func TestShellQuestionDockPagesThePrompts(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":5,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it"}],"multiple":false},`+
			`{"header":"Tag","question":"Name the release?","options":[{"label":"v1"}],"multiple":false}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the question dock to show")
	if h.tt.HasText("Name the release?") {
		t.Errorf("the second prompt shows before its turn: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Continue"); err != nil {
		t.Fatalf("advance the page: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("Name the release?") {
		t.Errorf("the second prompt never showed: %q", h.tt.Texts())
	}
	if err := h.tt.Click("v1"); err != nil {
		t.Fatalf("choose the second page's option: %v", err)
	}
	awaitReplyPost(t, h, 1, "the reply to reach the server")
	body := h.fake.lastPost("/reply")
	if !strings.Contains(body, `"answers":[[],["v1"]]`) {
		t.Errorf("the submit lost the page's split: %s", body)
	}

	// Escape steps back a prompt, then dismisses on the first.
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a1-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a1-7b1c-7d2e-8f3a-123456789abc","createdAt":6,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it"}],"multiple":false},`+
			`{"header":"Tag","question":"Name the release?","options":[{"label":"v1"}],"multiple":false}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the next question dock to show")
	if err := h.tt.Click("Continue"); err != nil {
		t.Fatalf("advance the page: %v", err)
	}
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if !h.tt.HasText("Ship to staging now?") || h.tt.HasText("Name the release?") {
		t.Errorf("the escape did not step back: %q", h.tt.Texts())
	}
	h.tt.Key(0, ui.KeyEscape)
	awaitReplyPost(t, h, 2, "the second reply to reach the server")
	if body := h.fake.lastPost("/reply"); !strings.Contains(body, `"dismissed":true`) {
		t.Errorf("the second escape did not dismiss: %s", body)
	}
}

// Dismiss is an explicit skip: the reply marks itself dismissed, with the
// optional note.
func TestShellQuestionDockSkipsWithTheNote(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":%q,"sessionID":%q,"workspaceID":%q,"callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":5,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it"}],"multiple":false}]}}`,
		wireQuestionID, wireSession, wireWorkspace)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the question dock to show")

	if err := h.tt.Click("Optional note for a skip"); err != nil {
		t.Fatalf("focus the note: %v", err)
	}
	h.tt.Type("not while it deletes files")
	if err := h.tt.Click("Dismiss"); err != nil {
		t.Fatalf("click Dismiss: %v", err)
	}
	awaitReplyPost(t, h, 1, "the reply to reach the server")
	body := h.fake.lastPost("/reply")
	if !strings.Contains(body, `"dismissed":true`) {
		t.Errorf("the skip lost its dismissal: %s", body)
	}
	if !strings.Contains(body, "not while it deletes files") {
		t.Errorf("the skip lost the note: %s", body)
	}
}

// Two clients racing a reply auto-dismiss the loser with the
// handled-on-another-device notice: the sheet whose ask another client
// resolved shows the notice instead of vanishing silently.
func TestShellSheetsAutoDismissWithTheHandledElsewhereNotice(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the approval dock to show")

	h.fake.publish(wireEnvelope("permission.replied", wireSession, fmt.Sprintf(
		`{"requestID":%q,"sessionID":%q,"decision":"reject","actor":"dev_2","at":9}`,
		wireAskID, wireSession)))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool {
		return !tt.HasText("Confirm") && tt.HasText("another device")
	}, "the notice to replace the dock")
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
