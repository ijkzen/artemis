package clientcore_test

import (
	"encoding/json"
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// Invariant: HeldQueueSendChoice mirrors ZCode's choice predicate (idle +
// completed/interrupted + queueLength > 0 + autoDrain false) and never fires
// for running turns, unpaused queues, steer-only queues, or stale projections.
func TestHeldQueueSendChoicePredicate(t *testing.T) {
	t.Parallel()
	base := func() clientcore.SessionProjection {
		p := clientcore.SessionProjection{
			Session: protocol.Session{
				Status:           protocol.SessionStatusIdle,
				InboxPaused:      protocol.NewOptBool(true),
				InboxPauseReason: protocol.NewOptSessionInboxPauseReason(protocol.SessionInboxPauseReasonStopped),
			},
			Execution: &protocol.ExecutionState{Status: protocol.ExecutionStatusInterrupted},
			Inbox: []protocol.InboxItem{
				{ID: "q1", MessageID: "m1", Delivery: protocol.InboxDeliveryQueue, State: protocol.InboxStatePending},
			},
		}
		return p
	}

	p := base()
	ids, ok := clientcore.HeldQueueSendChoice(&p, protocol.InboxDeliveryQueue)
	if !ok || len(ids) != 1 || ids[0] != "q1" {
		t.Fatalf("idle stopped queue: ids=%v ok=%v, want q1/true", ids, ok)
	}

	running := base()
	running.Execution.Status = protocol.ExecutionStatusRunning
	if _, ok := clientcore.HeldQueueSendChoice(&running, protocol.InboxDeliveryQueue); ok {
		t.Error("running turn must not trigger choice dialog")
	}

	busy := base()
	busy.Session.Status = protocol.SessionStatusBusy
	if _, ok := clientcore.HeldQueueSendChoice(&busy, protocol.InboxDeliveryQueue); ok {
		t.Error("busy session status must not trigger choice dialog")
	}

	errorPaused := base()
	errorPaused.Session.InboxPauseReason = protocol.NewOptSessionInboxPauseReason(protocol.SessionInboxPauseReasonError)
	if _, ok := clientcore.HeldQueueSendChoice(&errorPaused, protocol.InboxDeliveryQueue); ok {
		t.Error("error-paused queue uses ZCode error phase (no completed choice dialog)")
	}

	notPaused := base()
	notPaused.Session.InboxPaused = protocol.NewOptBool(false)
	if _, ok := clientcore.HeldQueueSendChoice(&notPaused, protocol.InboxDeliveryQueue); ok {
		t.Error("unpaused queue must not trigger choice dialog")
	}

	steerOnly := base()
	steerOnly.Inbox[0].Delivery = protocol.InboxDeliverySteer
	if _, ok := clientcore.HeldQueueSendChoice(&steerOnly, protocol.InboxDeliveryQueue); ok {
		t.Error("steer-only pending items must not count as queue length")
	}

	stale := base()
	stale.Stale = true
	if _, ok := clientcore.HeldQueueSendChoice(&stale, protocol.InboxDeliveryQueue); ok {
		t.Error("stale projection must not trigger choice dialog")
	}

	if _, ok := clientcore.HeldQueueSendChoice(&p, protocol.InboxDeliverySteer); ok {
		t.Error("steer delivery send must not trigger choice dialog")
	}
}

// Invariant: live SSE fold keeps an interrupted user message in Messages,
// consumes its inbox item, keeps hidden interrupt marker messages out of
// Messages, marks its TurnTiming interrupted, and maps cancelled tools to
// stopped while keeping their own error text.
func TestClientFoldInterruptKeepsBubbleAndMarksToolStopped(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	sess := protocol.ID(testSession)
	s := emptySync(sess)
	s.Inbox = []protocol.InboxItem{{
		ID: "msg_keep", MessageID: "msg_keep", Delivery: protocol.InboxDeliveryQueue, State: protocol.InboxStatePending,
	}}
	s.Messages = []protocol.Message{
		{ID: "msg_keep", Role: protocol.MessageRoleUser, Text: "keep me", Status: protocol.MessageStatusComplete},
		{ID: "msg_asst_live", Role: protocol.MessageRoleAssistant, Text: "calling tool", Status: protocol.MessageStatusComplete},
	}
	fake.setSync(sess, s)
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, sess)

	fake.publish(durableEvent(protocol.EventToolCalled, &protocol.ToolCalledData{
		ToolCallID: "tc_stop", Tool: "bash", Input: json.RawMessage(`{"command":"sleep 5"}`), MessageID: "msg_asst_live",
	}, sess, 2, protocol.EventVersion1))
	fake.publish(durableEvent(protocol.EventToolFailed, &protocol.ToolFailedData{
		ToolCallID: "tc_stop", Tool: "bash",
		Error: protocol.ToolErrorData{
			Type: "aborted", Message: "The tool call was cancelled.", Metadata: json.RawMessage(`{"userStopped":true}`),
		},
	}, sess, 3, protocol.EventVersion1))
	fake.publish(durableEvent(protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: "msg_keep"}, sess, 4, protocol.EventVersion1))
	fake.publish(durableEvent(protocol.EventMessageCreated, &protocol.MessageCreatedData{
		MessageID: "msg_hidden_marker", Role: protocol.MessageRoleUser,
		Text: "[Request interrupted by user]", Notice: protocol.MessageNoticeInterrupt,
	}, sess, 5, protocol.EventVersion1))
	fake.publish(durableEvent(protocol.EventExecutionInterrupted, &protocol.ExecutionInterruptedData{
		Reason: protocol.InterruptReasonUser,
	}, sess, 6, protocol.EventVersion1))

	awaitCore(t, func() bool {
		proj, ok := server.Session(sess)
		if !ok || proj.Execution == nil || proj.Execution.Status != protocol.ExecutionStatusInterrupted {
			return false
		}
		timing, hasTiming := proj.TurnTimings["msg_keep"]
		return hasTiming && timing.Status == protocol.ExecutionStatusInterrupted
	}, "interrupted turn timing in live fold")

	proj, _ := server.Session(sess)
	if len(proj.Inbox) != 0 {
		t.Errorf("consumed item still in proj.Inbox: %+v", proj.Inbox)
	}
	sawPrompt := false
	for _, m := range proj.Messages {
		if m.ID == "msg_hidden_marker" || m.Text == "[Request interrupted by user]" {
			t.Errorf("hidden interrupt marker leaked into proj.Messages: %+v", m)
		}
		if m.ID == "msg_keep" {
			sawPrompt = true
		}
	}
	if !sawPrompt {
		t.Fatal("interrupted prompt disappeared from proj.Messages")
	}
	if tm := proj.TurnTimings["msg_keep"]; tm.Status != protocol.ExecutionStatusInterrupted || !tm.Ended.IsSet() {
		t.Errorf("TurnTiming for stopped prompt = %+v, want interrupted with Ended", tm)
	}

	foundTool := false
	for _, m := range proj.Messages {
		for _, call := range m.ToolCalls {
			if call.ToolCallID == "tc_stop" {
				foundTool = true
				if call.Status != protocol.ToolCallStatusStopped {
					t.Errorf("tool call status = %q, want stopped", call.Status)
				}
				if call.Error.Value.Message != "The tool call was cancelled." {
					t.Errorf("tool error message changed = %q", call.Error.Value.Message)
				}
			}
		}
	}
	if !foundTool {
		// applyToolCalled may key ToolCalls onto the assistant message only after
		// message start: if none found, the status fold failed to attach the call.
		t.Fatal("tool call tc_stop not found in projection messages")
	}
}
