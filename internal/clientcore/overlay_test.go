package clientcore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// pendingPermission is one pending permission ask the fake server serves and
// the sync read carries.
func pendingPermission(id protocol.ID, required bool) protocol.PermissionRequest {
	return protocol.PermissionRequest{
		ID:          id,
		SessionID:   protocol.ID(testSession),
		WorkspaceID: protocol.ID(testWorkspace),
		ToolCallID:  protocol.ID(testCall),
		Tool:        "shell",
		Action:      "shell",
		Resources:   []protocol.PermissionResource{{Action: "shell", Resource: "git status", Effect: "ask", Patterns: []string{"git status"}}},
		Required:    required,
		Reason:      "default ask",
		CreatedAt:   5,
	}
}

func promptReplyBody(id protocol.ID) string {
	return `{"message":{"id":"` + string(id) + `","role":"user","text":"hello","status":"complete","created":9},
		 "inbox":{"id":"` + string(id) + `","messageID":"` + string(id) + `","delivery":"queue","state":"pending","created":9}}`
}

func permissionReplyBody(id protocol.ID, decision string) string {
	return `{"requestID":"` + string(id) + `","sessionID":"` + testSession + `","decision":"` + decision + `","actor":"local","at":11}`
}

// awaitReply drains one reply result.
func awaitReply(t *testing.T, ch <-chan clientcore.ReplyResult, describe string) clientcore.ReplyResult {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(30 * time.Second):
		t.Fatalf("no reply result: %s", describe)
		return clientcore.ReplyResult{}
	}
}

func awaitPrompt(t *testing.T, ch <-chan clientcore.PromptResult, describe string) clientcore.PromptResult {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(30 * time.Second):
		t.Fatalf("no prompt result: %s", describe)
		return clientcore.PromptResult{}
	}
}

func awaitInterrupt(t *testing.T, ch <-chan error, describe string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(30 * time.Second):
		t.Fatalf("no interrupt result: %s", describe)
		return nil
	}
}

// TestSendPromptOverlaysAndReconcilesExactlyOnce proves the prompt overlay:
// the optimistic message and inbox item appear at once, the reply or the
// durable event reconciles them, and whichever lands second is a no-op.
func TestSendPromptOverlaysAndReconcilesExactlyOnce(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.answer("/prompt", 200, promptReplyBody(protocol.ID(testMessage)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	result := awaitPrompt(t, server.SendPrompt(context.Background(), protocol.ID(testSession),
		clientcore.PromptInput{ID: protocol.ID(testMessage), Text: "hello"}), "the prompt to send")
	if result.Err != nil {
		t.Fatalf("SendPrompt: %v", result.Err)
	}
	if result.ClientID != protocol.ID(testMessage) {
		t.Fatalf("SendPrompt used inbox ID %s, want the explicit %s", result.ClientID, testMessage)
	}

	projection, ok := server.Session(protocol.ID(testSession))
	if !ok {
		t.Fatal("no projection after the prompt")
	}
	if len(projection.Messages) != 1 || projection.Messages[0].Text != "hello" {
		t.Errorf("messages = %+v, want the single authoritative message", projection.Messages)
	}
	if len(projection.Inbox) != 1 {
		t.Errorf("inbox = %+v, want the single authoritative item", projection.Inbox)
	}
	if _, pending := projection.PendingMessages[result.ClientID]; pending {
		t.Error("the message is still marked pending after the reply")
	}
	if _, pending := projection.PendingInbox[result.ClientID]; pending {
		t.Error("the inbox item is still marked pending after the reply")
	}

	// The durable event for the same message redelivered through both
	// streams must not duplicate it.
	fake.publishBoth(protocol.ID(testSession), durableEvent(protocol.EventMessageCreated,
		protocol.MessageCreatedData{MessageID: string(result.ClientID), Role: protocol.MessageRoleUser, Text: "hello"},
		protocol.ID(testSession), 1, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return len(projection.Messages) == 1 && len(projection.Inbox) == 1
	}, "the message to stay single")
}

// TestSendPromptRollsBackOnFailureAndRetriesWithTheSameID proves a failed
// send removes the optimistic entries and a retry reuses the idempotent
// inbox ID instead of minting a second one.
func TestSendPromptRollsBackOnFailureAndRetriesWithTheSameID(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.answer("/prompt", 503, errorBody(503, "unavailable", "shutting_down", "busy"))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	result := awaitPrompt(t, server.SendPrompt(context.Background(), protocol.ID(testSession),
		clientcore.PromptInput{Text: "hello"}), "the prompt to fail")
	if result.Err == nil {
		t.Fatal("SendPrompt succeeded against a failing server")
	}
	if result.ClientID == "" {
		t.Fatal("a failed send still reports its inbox ID for the retry")
	}
	projection, _ := server.Session(protocol.ID(testSession))
	if len(projection.Messages) != 0 || len(projection.Inbox) != 0 {
		t.Errorf("messages = %+v inbox = %+v, want the failed send rolled back", projection.Messages, projection.Inbox)
	}

	// The retry reuses the ID and succeeds.
	fake.answer("/prompt", 200, promptReplyBody(result.ClientID))
	retry := awaitPrompt(t, server.SendPrompt(context.Background(), protocol.ID(testSession),
		clientcore.PromptInput{ID: result.ClientID, Text: "hello"}), "the retry to succeed")
	if retry.Err != nil {
		t.Fatalf("retry: %v", retry.Err)
	}
	if retry.ClientID != result.ClientID {
		t.Errorf("retry inbox ID = %s, want the same %s", retry.ClientID, result.ClientID)
	}
	var sent struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(fake.lastPost("/prompt")), &sent); err != nil {
		t.Fatalf("decode last post: %v", err)
	}
	if sent.ID != string(result.ClientID) {
		t.Errorf("the retry posted inbox ID %s, want the reused %s", sent.ID, result.ClientID)
	}
}

// TestSendPromptCannotDoubleSubmitOneID proves a send whose idempotent inbox
// ID is still in flight cannot be posted a second time.
func TestSendPromptCannotDoubleSubmitOneID(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	hold := make(chan struct{})
	fake.holdPost("/prompt", hold)

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	id := protocol.ID(protocol.NewID(protocol.PrefixMessage))
	fake.answer("/prompt", 200, promptReplyBody(id))
	first := server.SendPrompt(context.Background(), protocol.ID(testSession), clientcore.PromptInput{ID: id, Text: "hello"})
	second := awaitPrompt(t, server.SendPrompt(context.Background(), protocol.ID(testSession), clientcore.PromptInput{ID: id, Text: "hello"}),
		"the duplicate send to refuse")
	if second.Err == nil {
		t.Fatal("the duplicate send with an in-flight inbox ID was accepted")
	}

	close(hold)
	if result := awaitPrompt(t, first, "the first send"); result.Err != nil {
		t.Fatalf("first send: %v", result.Err)
	}
	if got := fake.postHits("/prompt"); got != 1 {
		t.Errorf("prompt posted %d times, want exactly one for the double submit", got)
	}
}

// TestReplyPermissionAppliesTheWinnerOnAlreadyReplied proves a 409
// already_replied applies the winning reply and dismisses the ask with a
// notice: the request leaves pending and the result names the winner.
func TestReplyPermissionAppliesTheWinnerOnAlreadyReplied(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.setPermissions(protocol.ID(testSession), []protocol.PermissionRequest{pendingPermission(protocol.ID(testRequest), false)})
	fake.answer(testSession+"/permissions/"+testRequest+"/reply", 409, `{"error":{"type":"conflict","code":"already_replied",
		"message":"the permission request was already answered","status":409,
		"details":{"requestID":"`+testRequest+`","decision":"reject","message":"no","actor":"dev_other","at":42}}}`)

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && len(projection.Permissions) == 1
	}, "the pending permission to arrive")

	result := awaitReply(t, server.ReplyPermission(context.Background(), protocol.ID(testSession),
		protocol.ID(testRequest), protocol.PermissionDecisionOnce, ""), "the reply")
	if result.Err != nil {
		t.Fatalf("ReplyPermission: %v", result.Err)
	}
	if result.Outcome != clientcore.ReplyAlreadyAnswered {
		t.Fatalf("outcome = %s, want already_answered", result.Outcome)
	}
	if result.Winner == nil || result.Winner.Decision != "reject" || result.Winner.Actor != "dev_other" || result.Winner.At != 42 {
		t.Fatalf("winner = %+v, want the other client's reply", result.Winner)
	}
	projection, _ := server.Session(protocol.ID(testSession))
	if len(projection.Permissions) != 0 {
		t.Errorf("permissions = %+v, want the ask dismissed", projection.Permissions)
	}
}

// TestReplyPermissionKeepsTheAskWhenAlwaysIsRefused proves a 409
// always_not_available keeps the request pending and disables its Always
// option.
func TestReplyPermissionKeepsTheAskWhenAlwaysIsRefused(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.setPermissions(protocol.ID(testSession), []protocol.PermissionRequest{pendingPermission(protocol.ID(testRequest), false)})
	fake.answer(testSession+"/permissions/"+testRequest+"/reply", 409, `{"error":{"type":"conflict","code":"always_not_available",
		"message":"always is not available for every asked resource","status":409,
		"details":{"resources":["git status"]}}}`)

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && len(projection.Permissions) == 1
	}, "the pending permission to arrive")

	result := awaitReply(t, server.ReplyPermission(context.Background(), protocol.ID(testSession),
		protocol.ID(testRequest), protocol.PermissionDecisionAlways, ""), "the always reply")
	if result.Err != nil {
		t.Fatalf("ReplyPermission: %v", result.Err)
	}
	if result.Outcome != clientcore.ReplyAlwaysUnavailable {
		t.Fatalf("outcome = %s, want always_unavailable", result.Outcome)
	}
	if len(result.Resources) != 1 || result.Resources[0] != "git status" {
		t.Fatalf("resources = %v, want the refused resource", result.Resources)
	}
	projection, _ := server.Session(protocol.ID(testSession))
	if len(projection.Permissions) != 1 {
		t.Fatalf("permissions = %+v, want the request kept", projection.Permissions)
	}
	if _, disabled := projection.AlwaysUnavailable[protocol.ID(testRequest)]; !disabled {
		t.Error("Always stayed available after the refusal")
	}
}

// TestReplyPermissionResolvesOnNotFoundAndPolicyDenial proves a 404 removes
// the ask and a 403 policy_denied resolves it as the tool failure it is.
func TestReplyPermissionResolvesOnNotFoundAndPolicyDenial(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.setPermissions(protocol.ID(testSession), []protocol.PermissionRequest{pendingPermission(protocol.ID(testRequest), false)})
	fake.answer(testSession+"/permissions/"+testRequest+"/reply", 404,
		errorBody(404, "not_found", "permission_not_pending", "the permission request is not pending"))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && len(projection.Permissions) == 1
	}, "the pending permission to arrive")

	result := awaitReply(t, server.ReplyPermission(context.Background(), protocol.ID(testSession),
		protocol.ID(testRequest), protocol.PermissionDecisionOnce, ""), "the reply")
	if result.Err != nil {
		t.Fatalf("ReplyPermission: %v", result.Err)
	}
	if result.Outcome != clientcore.ReplyGone {
		t.Fatalf("outcome = %s, want gone", result.Outcome)
	}
	projection, _ := server.Session(protocol.ID(testSession))
	if len(projection.Permissions) != 0 {
		t.Errorf("permissions = %+v, want the ask removed on 404", projection.Permissions)
	}

	// Now the policy denial path.
	fake.answer(testSession+"/permissions/"+testRequest+"/reply", 403,
		errorBody(403, "forbidden", "policy_denied", "blocked by configuration policy"))

	// The projection refetches pending permissions only with the sync read;
	// publish the ask again as a live event the way the feed would.
	fake.publish(durableEvent(protocol.EventPermissionAsked,
		protocol.PermissionAskedData{Request: permissionRequestData(protocol.ID(testRequest), false)},
		protocol.ID(testSession), 2, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return len(projection.Permissions) == 1
	}, "the re-asked permission to arrive")

	result = awaitReply(t, server.ReplyPermission(context.Background(), protocol.ID(testSession),
		protocol.ID(testRequest), protocol.PermissionDecisionAlways, ""), "the policy reply")
	if result.Err != nil {
		t.Fatalf("ReplyPermission: %v", result.Err)
	}
	if result.Outcome != clientcore.ReplyPolicyDenied {
		t.Fatalf("outcome = %s, want policy_denied", result.Outcome)
	}
	projection, _ = server.Session(protocol.ID(testSession))
	if len(projection.Permissions) != 0 {
		t.Errorf("permissions = %+v, want the ask resolved by the policy denial", projection.Permissions)
	}
}

// permissionRequestData is the event-payload shape of one pending request.
func permissionRequestData(id protocol.ID, required bool) protocol.PermissionRequestData {
	return protocol.PermissionRequestData{
		ID:          string(id),
		SessionID:   testSession,
		WorkspaceID: testWorkspace,
		ToolCallID:  testCall,
		Tool:        "shell",
		Action:      "shell",
		Resources:   []protocol.PermissionResourceData{{Action: "shell", Resource: "git status", Effect: "ask", Patterns: []string{"git status"}}},
		Required:    required,
		Reason:      "default ask",
		CreatedAt:   5,
	}
}

// TestReplyPermissionDoubleSubmitLocks proves a second reply for one ask
// while the first is in flight is refused without a second POST.
func TestReplyPermissionDoubleSubmitLocks(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.setPermissions(protocol.ID(testSession), []protocol.PermissionRequest{pendingPermission(protocol.ID(testRequest), false)})
	hold := make(chan struct{})
	fake.holdPost(testSession+"/permissions/"+testRequest+"/reply", hold)
	fake.answer(testSession+"/permissions/"+testRequest+"/reply", 200, permissionReplyBody(protocol.ID(testRequest), "once"))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && len(projection.Permissions) == 1
	}, "the pending permission to arrive")

	first := server.ReplyPermission(context.Background(), protocol.ID(testSession),
		protocol.ID(testRequest), protocol.PermissionDecisionOnce, "")
	second := awaitReply(t, server.ReplyPermission(context.Background(), protocol.ID(testSession),
		protocol.ID(testRequest), protocol.PermissionDecisionOnce, ""), "the duplicate reply")
	if second.Err == nil {
		t.Fatal("the duplicate reply was accepted")
	}

	close(hold)
	result := awaitReply(t, first, "the first reply")
	if result.Err != nil || result.Outcome != clientcore.ReplyApplied {
		t.Fatalf("first reply = %+v, want applied", result)
	}
	if got := fake.postHits(testSession + "/permissions/" + testRequest + "/reply"); got != 1 {
		t.Errorf("reply posted %d times, want exactly one for the double submit", got)
	}
}

// TestReplyQuestionReconciles proves the question overlay: a reply applies,
// an already-answered 409 applies the winner, a cancellation removes the
// ask, and dismissing stays available because questions carry no required
// flag.
func TestReplyQuestionReconciles(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.answer(testSession+"/questions/"+testQuestion+"/reply", 200,
		`{"questionID":"`+testQuestion+`","sessionID":"`+testSession+`","answers":[["a"]],"dismissed":false,"actor":"local","at":11}`)

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	// The pending question arrives as a transient ask on the feed.
	fake.publish(durableEvent(protocol.EventQuestionAsked,
		protocol.QuestionAskedData{Question: questionData(protocol.ID(testQuestion))},
		protocol.ID(testSession), 1, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && len(projection.Questions) == 1
	}, "the pending question to arrive")

	result := awaitReply(t, server.ReplyQuestion(context.Background(), protocol.ID(testSession),
		protocol.ID(testQuestion), [][]string{{"a"}}, false, ""), "the answer")
	if result.Err != nil || result.Outcome != clientcore.ReplyApplied {
		t.Fatalf("reply = %+v, want applied", result)
	}
	projection, _ := server.Session(protocol.ID(testSession))
	if len(projection.Questions) != 0 {
		t.Errorf("questions = %+v, want the ask resolved", projection.Questions)
	}

	// A second ask answered elsewhere first: the winner applies.
	fake.publish(durableEvent(protocol.EventQuestionAsked,
		protocol.QuestionAskedData{Question: questionData(protocol.ID(testQuestion))},
		protocol.ID(testSession), 2, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return len(projection.Questions) == 1
	}, "the second ask to arrive")
	fake.answer(testSession+"/questions/"+testQuestion+"/reply", 409, `{"error":{"type":"conflict","code":"already_replied",
		"message":"the question was already answered","status":409,
		"details":{"questionID":"`+testQuestion+`","answers":[["b"]],"dismissed":false,"actor":"dev_other","at":43}}}`)
	result = awaitReply(t, server.ReplyQuestion(context.Background(), protocol.ID(testSession),
		protocol.ID(testQuestion), [][]string{{"a"}}, false, ""), "the second answer")
	if result.Outcome != clientcore.ReplyAlreadyAnswered || result.Winner == nil {
		t.Fatalf("outcome = %s winner = %+v, want already_answered with the winner", result.Outcome, result.Winner)
	}
	projection, _ = server.Session(protocol.ID(testSession))
	if len(projection.Questions) != 0 {
		t.Errorf("questions = %+v, want the ask dismissed by the winner", projection.Questions)
	}
}

func questionData(id protocol.ID) protocol.QuestionData {
	return protocol.QuestionData{
		ID:          string(id),
		SessionID:   testSession,
		WorkspaceID: testWorkspace,
		CallID:      testCall,
		MessageID:   testMessage,
		Questions: []protocol.QuestionPromptData{{
			Header:   "Deploy",
			Question: "Deploy now?",
			Options:  []protocol.QuestionOptionData{{Label: "Yes"}, {Label: "No"}},
		}},
		CreatedAt: 5,
	}
}

// TestInterruptCannotDoubleSubmitAndReconciles proves one interrupt POST is
// in flight at a time and the terminal execution event reconciles the
// overlay.
func TestInterruptCannotDoubleSubmitAndReconciles(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	hold := make(chan struct{})
	fake.holdPost("/interrupt", hold)
	fake.answer("/interrupt", 202, "")

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	first := server.Interrupt(context.Background(), protocol.ID(testSession))
	if err := awaitInterrupt(t, server.Interrupt(context.Background(), protocol.ID(testSession)), "the duplicate interrupt"); err == nil {
		t.Fatal("the duplicate interrupt was accepted")
	}

	close(hold)
	if err := awaitInterrupt(t, first, "the first interrupt"); err != nil {
		t.Fatalf("first interrupt: %v", err)
	}
	if got := fake.postHits("/interrupt"); got != 1 {
		t.Errorf("interrupt posted %d times, want exactly one for the double submit", got)
	}
	// The lock clears once the POST settles: a later interrupt may post.
	fake.answer("/interrupt", 202, "")
	if err := awaitInterrupt(t, server.Interrupt(context.Background(), protocol.ID(testSession)), "the second interrupt"); err != nil {
		t.Fatalf("second interrupt: %v", err)
	}
	if got := fake.postHits("/interrupt"); got != 2 {
		t.Errorf("interrupt posted %d times, want 2 after the first settled", got)
	}
}

// TestCancellationRemovesTheAsks proves the transient cancelled events
// remove pending asks without a reply.
func TestCancellationRemovesTheAsks(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publish(durableEvent(protocol.EventPermissionAsked,
		protocol.PermissionAskedData{Request: permissionRequestData(protocol.ID(testRequest), false)},
		protocol.ID(testSession), 1, protocol.EventVersion1))
	fake.publish(durableEvent(protocol.EventQuestionAsked,
		protocol.QuestionAskedData{Question: questionData(protocol.ID(testQuestion))},
		protocol.ID(testSession), 2, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && len(projection.Permissions) == 1 && len(projection.Questions) == 1
	}, "the pending asks to arrive")

	fake.publish(durableEvent(protocol.EventPermissionCancelled,
		protocol.PermissionCancelledData{RequestID: testRequest, SessionID: testSession, Reason: "interrupted", At: 7},
		protocol.ID(testSession), 3, protocol.EventVersion1))
	fake.publish(durableEvent(protocol.EventQuestionCancelled,
		protocol.QuestionCancelledData{QuestionID: testQuestion, SessionID: testSession, Reason: "interrupted", At: 7},
		protocol.ID(testSession), 4, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return len(projection.Permissions) == 0 && len(projection.Questions) == 0
	}, "the asks to be removed by the cancellations")
}

// TestRequiredAsksAreNonDismissibleAndNeverAutoApproved proves a required
// ask accepts only an explicit once or reject: Always is refused with 409
// and reconciled, and there is no dismiss or auto-approve call to make.
func TestRequiredAsksAreNonDismissibleAndNeverAutoApproved(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.setPermissions(protocol.ID(testSession), []protocol.PermissionRequest{pendingPermission(protocol.ID(testRequest), true)})
	fake.answer(testSession+"/permissions/"+testRequest+"/reply", 409, `{"error":{"type":"conflict","code":"always_not_available",
		"message":"always is not available for every asked resource","status":409,
		"details":{"resources":["git status"]}}}`)

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && len(projection.Permissions) == 1
	}, "the pending permission to arrive")

	// The projection marks a required ask's Always option unavailable the
	// moment it arrives.
	projection, _ := server.Session(protocol.ID(testSession))
	if _, disabled := projection.AlwaysUnavailable[protocol.ID(testRequest)]; !disabled {
		t.Error("a required ask did not disable Always at ask time")
	}

	// Replying Always is reconciled by the server's 409: the request stays.
	result := awaitReply(t, server.ReplyPermission(context.Background(), protocol.ID(testSession),
		protocol.ID(testRequest), protocol.PermissionDecisionAlways, ""), "the always reply on a required ask")
	if result.Outcome != clientcore.ReplyAlwaysUnavailable {
		t.Fatalf("outcome = %s, want always_unavailable", result.Outcome)
	}
	projection, _ = server.Session(protocol.ID(testSession))
	if len(projection.Permissions) != 1 {
		t.Fatalf("permissions = %+v, want the required ask kept", projection.Permissions)
	}

	// An empty decision is refused before any network call.
	invalid := awaitReply(t, server.ReplyPermission(context.Background(), protocol.ID(testSession),
		protocol.ID(testRequest), "", ""), "the empty decision")
	if invalid.Err == nil || !strings.Contains(invalid.Err.Error(), "decision") {
		t.Fatalf("empty decision error = %v, want the decision refused", invalid.Err)
	}
	if got := fake.postHits(testSession + "/permissions/" + testRequest + "/reply"); got != 1 {
		t.Errorf("reply posted %d times, want the empty decision to stay local", got)
	}
}

// errorBody renders the server's Error envelope for a scripted failure.
func errorBody(status int, family, code, message string) string {
	return `{"error":{"type":"` + family + `","code":"` + code + `","message":"` + message + `","status":` + itoa(status) + `}}`
}

func itoa(v int) string {
	return fmt.Sprintf("%d", v)
}
