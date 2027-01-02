package daemon

import (
	"encoding/json"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Invariant: server cold-sync tool status maps aborted cancellations and
// user-stopped boundary closes to stopped while keeping real failures failed.
func TestWireToolCallStatusMapsCancelledAndUserStoppedToStopped(t *testing.T) {
	cases := []struct {
		name string
		ex   state.ToolExchange
		want protocol.ToolCallStatus
	}{
		{"open", state.ToolExchange{Status: ""}, protocol.ToolCallStatusRunning},
		{"completed", state.ToolExchange{Status: "completed"}, protocol.ToolCallStatusSuccess},
		{"aborted clean cancel", state.ToolExchange{Status: "error",
			Error: &protocol.ToolErrorData{Type: "aborted", Message: "cancelled"}}, protocol.ToolCallStatusStopped},
		{"outcome unknown at user stop", state.ToolExchange{Status: "error",
			Error: &protocol.ToolErrorData{Type: "outcome_unknown", Metadata: json.RawMessage(`{"userStopped":true}`)}},
			protocol.ToolCallStatusStopped},
		{"real failure", state.ToolExchange{Status: "error",
			Error: &protocol.ToolErrorData{Type: "provider_error", Message: "boom"}}, protocol.ToolCallStatusFailed},
		{"outcome unknown unmarked stays failed", state.ToolExchange{Status: "error",
			Error: &protocol.ToolErrorData{Type: "outcome_unknown", Message: "unknown"}}, protocol.ToolCallStatusFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := wireToolCallStatus(tc.ex); got != tc.want {
				t.Fatalf("wireToolCallStatus = %q, want %q", got, tc.want)
			}
		})
	}
}
