package clientcore_test

import (
	"context"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// awaitProjection waits until the projection matches, then returns it.
func awaitProjection(t *testing.T, server *clientcore.ServerCore, ok func(clientcore.SessionProjection) bool) clientcore.SessionProjection {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		proj, ok2 := server.Session(protocol.ID(testSession))
		if ok2 && ok(proj) {
			return proj
		}
		if time.Now().After(deadline) {
			t.Fatalf("the projection never became ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A reply event that resolves an ask while this client only watched it — no
// reply of this client's was in flight — records the resolution on the
// projection, so the sheet that was showing the ask can say who handled it.
func TestResolutionRecordsRepliesFromElsewhere(t *testing.T) {
	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publish(durableEvent(protocol.EventPermissionAsked,
		protocol.PermissionAskedData{Request: permissionRequestData(protocol.ID(testRequest), false)},
		protocol.ID(testSession), 2, protocol.EventVersion1))
	awaitProjection(t, server, func(proj clientcore.SessionProjection) bool {
		return len(proj.Permissions) == 1
	})

	fake.publish(controlEvent(protocol.EventPermissionReplied,
		protocol.PermissionRepliedData{
			RequestID: testRequest, SessionID: testSession,
			Decision: "once", Actor: "dev_2", ClientID: "c2", At: 9,
		}, testSession))

	proj := awaitProjection(t, server, func(proj clientcore.SessionProjection) bool {
		return len(proj.Permissions) == 0
	})
	resolved, ok := proj.Resolved[protocol.ID(testRequest)]
	if !ok {
		t.Fatalf("the projection lost the resolution fact: %+v", proj.Resolved)
	}
	if resolved.Decision != "once" || resolved.Actor != "dev_2" || resolved.ClientID != "c2" {
		t.Errorf("resolution = %+v, want once by dev_2 (c2)", resolved)
	}
	if resolved.Cancelled {
		t.Errorf("a reply is not a cancellation: %+v", resolved)
	}
}

// A question resolved elsewhere records the winning answer, which the
// notice shows instead of a decision.
func TestResolutionRecordsWinningAnswers(t *testing.T) {
	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publish(controlEvent(protocol.EventQuestionAsked,
		protocol.QuestionAskedData{Question: protocol.QuestionData{
			ID: testQuestion, SessionID: testSession, WorkspaceID: testWorkspace,
			CallID: testCall, MessageID: testMessage, CreatedAt: 5,
		}}, testSession))
	awaitProjection(t, server, func(proj clientcore.SessionProjection) bool {
		return len(proj.Questions) == 1
	})

	fake.publish(controlEvent(protocol.EventQuestionReplied,
		protocol.QuestionRepliedData{
			QuestionID: testQuestion, SessionID: testSession,
			Answers: [][]string{{"Ship it"}}, Actor: "dev_2", At: 9,
		}, testSession))

	proj := awaitProjection(t, server, func(proj clientcore.SessionProjection) bool {
		return len(proj.Questions) == 0
	})
	resolved, ok := proj.Resolved[protocol.ID(testQuestion)]
	if !ok {
		t.Fatalf("the projection lost the resolution fact: %+v", proj.Resolved)
	}
	if resolved.Answered != "Ship it" {
		t.Errorf("resolution = %+v, want the winning answer", resolved)
	}
	if resolved.Decision != "" {
		t.Errorf("a question carries no decision: %+v", resolved)
	}
}

// A skipped question — an explicit dismiss from elsewhere — records the
// skip, so the notice says the ask was skipped rather than answered.
func TestResolutionRecordsSkips(t *testing.T) {
	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publish(controlEvent(protocol.EventQuestionAsked,
		protocol.QuestionAskedData{Question: protocol.QuestionData{
			ID: testQuestion, SessionID: testSession, WorkspaceID: testWorkspace,
			CallID: testCall, MessageID: testMessage, CreatedAt: 5,
		}}, testSession))
	awaitProjection(t, server, func(proj clientcore.SessionProjection) bool {
		return len(proj.Questions) == 1
	})

	fake.publish(controlEvent(protocol.EventQuestionReplied,
		protocol.QuestionRepliedData{
			QuestionID: testQuestion, SessionID: testSession,
			Dismissed: true, Actor: "dev_2", At: 9,
		}, testSession))

	proj := awaitProjection(t, server, func(proj clientcore.SessionProjection) bool {
		return len(proj.Questions) == 0
	})
	resolved, ok := proj.Resolved[protocol.ID(testQuestion)]
	if !ok {
		t.Fatalf("the projection lost the resolution fact: %+v", proj.Resolved)
	}
	if resolved.Dismissed != true {
		t.Errorf("resolution = %+v, want the skip marked", resolved)
	}
}

// A cancelled question — an interrupted run, a shutdown, a timeout — records
// the reason, which is not another device's doing.
func TestResolutionRecordsCancellations(t *testing.T) {
	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publish(controlEvent(protocol.EventQuestionAsked,
		protocol.QuestionAskedData{Question: protocol.QuestionData{
			ID: testQuestion, SessionID: testSession, WorkspaceID: testWorkspace,
			CallID: testCall, MessageID: testMessage, CreatedAt: 5,
		}}, testSession))
	awaitProjection(t, server, func(proj clientcore.SessionProjection) bool {
		return len(proj.Questions) == 1
	})

	fake.publish(controlEvent(protocol.EventQuestionCancelled,
		protocol.QuestionCancelledData{
			QuestionID: testQuestion, SessionID: testSession, Reason: "interrupted", At: 9,
		}, testSession))

	proj := awaitProjection(t, server, func(proj clientcore.SessionProjection) bool {
		return len(proj.Questions) == 0
	})
	resolved, ok := proj.Resolved[protocol.ID(testQuestion)]
	if !ok {
		t.Fatalf("the projection lost the cancellation fact: %+v", proj.Resolved)
	}
	if !resolved.Cancelled || resolved.Reason != "interrupted" {
		t.Errorf("resolution = %+v, want a cancellation with its reason", resolved)
	}
}

// A reply whose POST this client itself has in flight is its own: the
// projection records nothing, and the reply's own result carries the winner.
func TestResolutionSkipsOwnReplies(t *testing.T) {
	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.setPermissions(protocol.ID(testSession),
		[]protocol.PermissionRequest{pendingPermission(protocol.ID(testRequest), false)})
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitProjection(t, server, func(proj clientcore.SessionProjection) bool {
		return len(proj.Permissions) == 1
	})

	hold := make(chan struct{})
	// The scripted suffix registers the reply path, so the hold applies;
	// the server answers 409 already_replied, the race the server settles
	// for the client that answered second.
	fake.answer(testSession+"/permissions/"+testRequest+"/reply", 409, `{"error":{"type":"conflict","code":"already_replied",
		"message":"the permission request was already answered","status":409,
		"details":{"requestID":"`+testRequest+`","decision":"reject","actor":"dev_2","at":42}}}`)
	fake.holdPost(testSession+"/permissions/"+testRequest+"/reply", hold)
	result := server.ReplyPermission(context.Background(), protocol.ID(testSession),
		protocol.ID(testRequest), protocol.PermissionDecisionOnce, "")

	// The other client's winning reply reaches the feed while ours is on
	// the wire. The event waits behind the POST on the owner goroutine; the
	// hold's release lets the POST settle first, then the event applies.
	fake.publish(controlEvent(protocol.EventPermissionReplied,
		protocol.PermissionRepliedData{
			RequestID: testRequest, SessionID: testSession,
			Decision: "reject", Actor: "dev_2", At: 9,
		}, testSession))
	close(hold)

	proj := awaitProjection(t, server, func(proj clientcore.SessionProjection) bool {
		return len(proj.Permissions) == 0
	})
	if len(proj.Resolved) != 0 {
		t.Fatalf("our own race recorded a resolution fact: %+v", proj.Resolved)
	}

	settle := awaitReply(t, result, "the raced reply")
	if settle.Outcome != clientcore.ReplyAlreadyAnswered {
		t.Fatalf("outcome = %s, want already_answered", settle.Outcome)
	}
	if settle.Winner == nil || settle.Winner.Decision != "reject" {
		t.Fatalf("winner = %+v, want the other client's decision", settle.Winner)
	}
}

// Our own applied reply's broadcast never reads as handled elsewhere: the
// client that applied a reply remembers it, so the event that follows the
// POST records nothing.
func TestResolutionSkipsOwnAppliedReplyEvent(t *testing.T) {
	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.setPermissions(protocol.ID(testSession),
		[]protocol.PermissionRequest{pendingPermission(protocol.ID(testRequest), false)})
	fake.answer(testSession+"/permissions/"+testRequest+"/reply", 200,
		permissionReplyBody(protocol.ID(testRequest), "once"))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitProjection(t, server, func(proj clientcore.SessionProjection) bool {
		return len(proj.Permissions) == 1
	})

	settle := awaitReply(t, server.ReplyPermission(context.Background(), protocol.ID(testSession),
		protocol.ID(testRequest), protocol.PermissionDecisionOnce, ""), "the applied reply")
	if settle.Outcome != clientcore.ReplyApplied {
		t.Fatalf("outcome = %s, want applied", settle.Outcome)
	}

	// The server broadcasts our own reply; it reaches every client.
	fake.publish(controlEvent(protocol.EventPermissionReplied,
		protocol.PermissionRepliedData{
			RequestID: testRequest, SessionID: testSession,
			Decision: "once", Actor: "local", At: 9,
		}, testSession))
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return len(projection.ReplyingRequests) == 0
	}, "the reply mark to clear")
	if proj, _ := server.Session(protocol.ID(testSession)); len(proj.Resolved) != 0 {
		t.Fatalf("our own applied reply recorded a resolution fact: %+v", proj.Resolved)
	}
}
