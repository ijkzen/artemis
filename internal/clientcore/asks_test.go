package clientcore_test

import (
	"context"
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

const (
	askChildID      = "ses_0192f3b0-7b1c-7d2e-8f3a-1234567890c1"
	askGrandchildID = "ses_0192f3b1-7b1c-7d2e-8f3a-1234567890c2"
	askOtherRootID  = "ses_0192f3b2-7b1c-7d2e-8f3a-1234567890c3"

	askPermChild = "per_0192f3b3-7b1c-7d2e-8f3a-1234567890c4"
	askPermGrand = "per_0192f3b4-7b1c-7d2e-8f3a-1234567890c5"
	askQChild    = "que_0192f3b5-7b1c-7d2e-8f3a-1234567890c6"
)

func familySummaries() []protocol.Session {
	return []protocol.Session{
		{ID: testSession, WorkspaceID: testWorkspace, Directory: "/repo", Title: "Root", Status: protocol.SessionStatusBusy, Depth: protocol.NewOptInt64(0)},
		{ID: askChildID, WorkspaceID: testWorkspace, Directory: "/repo", Title: "Child worker", Status: protocol.SessionStatusBusy,
			ParentID: protocol.NewOptID(protocol.ID(testSession)), Depth: protocol.NewOptInt64(1)},
		{ID: askGrandchildID, WorkspaceID: testWorkspace, Directory: "/repo", Title: "Grandchild worker", Status: protocol.SessionStatusBusy,
			ParentID: protocol.NewOptID(protocol.ID(askChildID)), Depth: protocol.NewOptInt64(2)},
		{ID: askOtherRootID, WorkspaceID: testWorkspace, Directory: "/repo", Title: "Other root", Status: protocol.SessionStatusIdle, Depth: protocol.NewOptInt64(0)},
	}
}

func permAskData(session, id, toolCall string) protocol.PermissionAskedData {
	d := permissionRequestData(protocol.ID(id), false)
	d.SessionID = session
	d.ToolCallID = toolCall
	d.Resources = []protocol.PermissionResourceData{{Action: "shell", Resource: "git status", Effect: "ask", Patterns: []string{"git status"}}}
	return protocol.PermissionAskedData{Request: d}
}

func questionAskData(session, id string) protocol.QuestionAskedData {
	return protocol.QuestionAskedData{Question: protocol.QuestionData{
		ID: id, SessionID: session, WorkspaceID: testWorkspace,
		CallID: "call_" + id, MessageID: testMessage, CreatedAt: 7,
	}}
}

// TestSubagentAsksAggregateOntoRootAndReplyToOwningSession proves that pending
// asks from an unfocused direct child and a nested grandchild both appear on
// the root session's projection (without loading fake child transcripts or
// firing background notifications while the root is open in front of the
// user), and replies POST to the owning session's URL.
func TestSubagentAsksAggregateOntoRootAndReplyToOwningSession(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.setSummaries(familySummaries())
	// Script ONLY the child session's reply paths: a reply mistakenly posted
	// to the parent's URL gets a 404 and never counts as ReplyApplied here.
	fake.answer(askChildID+"/permissions/"+askPermChild+"/reply", 200,
		`{"requestID":"`+askPermChild+`","sessionID":"`+askChildID+`","decision":"once","actor":"local","at":12}`)
	fake.answer(askChildID+"/questions/"+askQChild+"/reply", 200,
		`{"questionID":"`+askQChild+`","sessionID":"`+askChildID+`","answers":[],"dismissed":false,"actor":"local","at":13}`)

	core, server := newCore(t, fake, nil)
	core.SetForeground(true)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitCore(t, func() bool {
		_, ok := server.Session(protocol.ID(testSession))
		return ok
	}, "root projection to sync")

	fake.publish(controlEvent(protocol.EventPermissionAsked, permAskData(askChildID, askPermChild, "call_c1"), askChildID))
	fake.publish(controlEvent(protocol.EventPermissionAsked, permAskData(askGrandchildID, askPermGrand, "call_g1"), askGrandchildID))
	fake.publish(controlEvent(protocol.EventQuestionAsked, questionAskData(askChildID, askQChild), askChildID))

	awaitCore(t, func() bool {
		proj, ok := server.Session(protocol.ID(testSession))
		return ok && len(proj.Permissions) == 2 && len(proj.Questions) == 1
	}, "both child and grandchild asks on root projection")

	// The child stays unfocused and has no fake loaded transcript projection.
	if containsProtocolID(server.Focus(), protocol.ID(askChildID)) {
		t.Fatal("child session unexpectedly focused")
	}
	if _, loaded := server.Session(protocol.ID(askChildID)); loaded {
		t.Fatal("unfocused child materialized a transcript projection just to carry asks")
	}
	// The root is open on a foreground window: its dock shows the cards, so
	// no background notification intent fires for root or child.
	if intents := core.Attention(); len(intents) != 0 {
		t.Fatalf("foreground root with visible child asks fired attention intents: %+v", intents)
	}

	// Reply to the child's permission while the child is unfocused.
	proj, _ := server.Session(protocol.ID(testSession))
	var childReq protocol.PermissionRequest
	for _, r := range proj.Permissions {
		if string(r.ID) == askPermChild {
			childReq = r
		}
	}
	if childReq.ID == "" || string(childReq.SessionID) != askChildID {
		t.Fatalf("aggregated permission lost owning SessionID: %+v", childReq)
	}
	replyResult := awaitReply(t, server.ReplyPermission(context.Background(),
		childReq.SessionID, childReq.ID, protocol.PermissionDecisionOnce, ""), "child permission reply")
	if replyResult.Outcome != clientcore.ReplyApplied || replyResult.Err != nil {
		t.Fatalf("child permission reply result = %+v, want applied", replyResult)
	}
	if got := fake.postHits(askChildID + "/permissions/" + askPermChild + "/reply"); got != 1 {
		t.Fatalf("POSTs to child permission reply path = %d, want 1", got)
	}

	// One sibling ask settled; the other two stay on root and replying the
	// question targets the child's questions endpoint too.
	awaitCore(t, func() bool {
		proj, _ := server.Session(protocol.ID(testSession))
		return len(proj.Permissions) == 1 && len(proj.Questions) == 1
	}, "settled permission to leave root projection, siblings intact")
	qResult := awaitReply(t, server.ReplyQuestion(context.Background(),
		protocol.ID(askChildID), protocol.ID(askQChild), [][]string{{"yes"}}, false, ""), "child question reply")
	if qResult.Outcome != clientcore.ReplyApplied || qResult.Err != nil {
		t.Fatalf("child question reply result = %+v, want applied", qResult)
	}
	if got := fake.postHits(askChildID + "/questions/" + askQChild + "/reply"); got != 1 {
		t.Fatalf("POSTs to child question reply path = %d, want 1", got)
	}
}

// TestSubagentAskAttentionBelongsToRootSession proves background asks from
// subagents raise attention on the root session row (never a hidden child
// row), that one child ask resolving does not clear a sibling's still-open
// intent, and that deleting the child clears its stale asks.
func TestSubagentAskAttentionBelongsToRootSession(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.setSync(protocol.ID(askOtherRootID), emptySync(protocol.ID(askOtherRootID)))
	fake.setSummaries(familySummaries())

	core, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(askOtherRootID))
	core.SetForeground(false)

	fake.publish(controlEvent(protocol.EventPermissionAsked, permAskData(askChildID, askPermChild, "call_c1"), askChildID))
	fake.publish(controlEvent(protocol.EventPermissionAsked, permAskData(askGrandchildID, askPermGrand, "call_g1"), askGrandchildID))

	awaitCore(t, func() bool {
		return len(attentionFor(core, testServer, protocol.ID(testSession))) == 1
	}, "one deduplicated approval intent on root session")
	if err := server.SetFocus([]protocol.ID{protocol.ID(askOtherRootID), protocol.ID(testSession)}); err != nil {
		t.Fatalf("SetFocus root alongside other root: %v", err)
	}
	awaitCore(t, func() bool {
		proj, ok := server.Session(protocol.ID(testSession))
		return ok && len(proj.Permissions) == 2
	}, "focusing root later keeps both already-observed child asks")
	if got := attentionFor(core, testServer, protocol.ID(askChildID)); len(got) != 0 {
		t.Fatalf("child session itself got an approval intent: %+v", got)
	}
	if got := attentionFor(core, testServer, protocol.ID(askGrandchildID)); len(got) != 0 {
		t.Fatalf("grandchild session itself got an approval intent: %+v", got)
	}

	// One of two asks resolves from another client: intent must stay alive.
	fake.publish(controlEvent(protocol.EventPermissionReplied, protocol.PermissionRepliedData{
		RequestID: askPermChild, SessionID: askChildID, Decision: "once", Actor: "dev_other", At: 12,
	}, protocol.ID(askChildID)))
	awaitCore(t, func() bool {
		proj, _ := server.Session(protocol.ID(testSession))
		return len(proj.Permissions) == 1
	}, "first permission to resolve on root projection")
	if got := attentionFor(core, testServer, protocol.ID(testSession)); len(got) != 1 {
		t.Fatalf("sibling ask still pending but root intent cleared: %+v", got)
	}

	// Deleting the intermediate child drops its own ask, and the grandchild
	// still resolves through the cached parent link to root; once the last
	// family ask resolves, root's approval intent clears.
	fake.publish(controlEvent(protocol.EventSessionDeleted, protocol.SessionDeletedData{}, protocol.ID(askChildID)))
	awaitCore(t, func() bool {
		proj, _ := server.Session(protocol.ID(testSession))
		return len(proj.Permissions) == 1 && proj.Permissions[0].ID == askPermGrand
	}, "deleted child's ask removed while grandchild ask stays")
	if got := attentionFor(core, testServer, protocol.ID(testSession)); len(got) != 1 {
		t.Fatalf("surviving grandchild ask lost root attention after child deletion: %+v", got)
	}
	fake.publish(controlEvent(protocol.EventPermissionReplied, protocol.PermissionRepliedData{
		RequestID: askPermGrand, SessionID: askGrandchildID, Decision: "once", Actor: "dev_other", At: 14,
	}, protocol.ID(askGrandchildID)))
	awaitCore(t, func() bool {
		return len(attentionFor(core, testServer, protocol.ID(testSession))) == 0
	}, "last family ask resolved clears root approval intent")
}

// TestSubagentColdStartRefetchesBusyChildAsks proves an ask that was already
// pending on a busy subagent BEFORE this client connected (so no live
// permission.asked event is ever emitted on the volatile feed) still reaches
// the root session's projection via the busy-child refetch.
func TestSubagentColdStartRefetchesBusyChildAsks(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.setSummaries(familySummaries())
	fake.setPermissions(askChildID, []protocol.PermissionRequest{{
		ID: askPermChild, SessionID: askChildID, WorkspaceID: testWorkspace,
		ToolCallID: "call_pre1", Tool: "bash", Action: "shell", Reason: "rule",
		CreatedAt: 3,
	}})
	fake.setQuestions(askChildID, []protocol.Question{{
		ID: askQChild, SessionID: askChildID, WorkspaceID: testWorkspace, CreatedAt: 4,
	}})

	core, server := newCore(t, fake, nil)
	core.SetForeground(true)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	awaitCore(t, func() bool {
		proj, ok := server.Session(protocol.ID(testSession))
		return ok && len(proj.Permissions) == 1 && len(proj.Questions) == 1
	}, "cold-start busy child permission and question on root projection")
	if intents := core.Attention(); len(intents) != 0 {
		t.Fatalf("cold-start ask on foreground root produced background intents: %+v", intents)
	}
}

func containsProtocolID(ids []protocol.ID, want protocol.ID) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}
