package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// TestProjectionFirstUserText protects the sidebar's provisional title: the
// earliest user message with text is the excerpt source, and a projection
// without one yields empty.
func TestProjectionFirstUserText(t *testing.T) {
	t.Parallel()

	proj := clientcore.SessionProjection{
		Messages: []protocol.Message{
			{ID: "msg_1", Role: protocol.MessageRoleUser, Text: ""},
			{ID: "msg_2", Role: protocol.MessageRoleAssistant, Text: "reply"},
			{ID: "msg_3", Role: protocol.MessageRoleUser, Text: "first prompt"},
		},
	}
	if got := proj.FirstUserText(); got != "first prompt" {
		t.Errorf("FirstUserText() = %q, want the first user text", got)
	}

	var empty clientcore.SessionProjection
	if got := empty.FirstUserText(); got != "" {
		t.Errorf("FirstUserText() on an empty projection = %q, want empty", got)
	}
}

// TestProjectionLastFailureReportsOnlyFailedExecutions protects the failure
// banner's source: only a failed terminal fact yields a reason, and its
// durable code, message, and execution ID survive the projection untouched.
func TestProjectionLastFailureReportsOnlyFailedExecutions(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		exec   *protocol.ExecutionState
		wantOK bool
	}{
		{name: "no execution", exec: nil},
		{name: "running", exec: &protocol.ExecutionState{
			ID: "evt_run", Status: protocol.ExecutionStatusRunning,
		}},
		{name: "succeeded", exec: &protocol.ExecutionState{
			ID: "evt_ok", Status: protocol.ExecutionStatusSucceeded,
		}},
		{name: "interrupted", exec: &protocol.ExecutionState{
			ID: "evt_stop", Status: protocol.ExecutionStatusInterrupted,
		}},
		{name: "failed", exec: &protocol.ExecutionState{
			ID:      "evt_fail",
			Status:  protocol.ExecutionStatusFailed,
			Code:    protocol.NewOptString("provider_unavailable"),
			Message: protocol.NewOptString("no model provider is configured"),
			Started: 10,
			Ended:   protocol.NewOptInt64(20),
		}, wantOK: true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			proj := clientcore.SessionProjection{Execution: tc.exec}
			failure, ok := proj.LastFailure()
			if ok != tc.wantOK {
				t.Fatalf("LastFailure() ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if failure.ExecutionID != "evt_fail" ||
				failure.Code != "provider_unavailable" ||
				failure.Message != "no model provider is configured" ||
				failure.Started != 10 || failure.Ended != 20 {
				t.Errorf("LastFailure() = %+v, want the execution's own facts", failure)
			}
		})
	}
}
