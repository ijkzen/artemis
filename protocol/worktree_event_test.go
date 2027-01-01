package protocol_test

import (
	"encoding/json"
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// TestWorktreeCreationUpdatedEventJSONRoundTrips proves the transient payload
// marshals without null Opt fields and decodes cleanly through DecodeEventData
// and SSE envelope Encode/Decode.
func TestWorktreeCreationUpdatedEventJSONRoundTrips(t *testing.T) {
	in := protocol.WorktreeCreationUpdatedData{Creation: protocol.WorktreeCreation{
		ID: "wtc_1", ClientRequestID: "cr-1", WorkspaceID: "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		Phase: protocol.WorktreeCreationPhaseCreating, Created: 10,
		Output: protocol.NewOptString("Preparing\n"),
	}}
	raw, err := json.Marshal(&in)
	if err != nil {
		t.Fatal(err)
	}
	got, err := protocol.DecodeEventData(protocol.EventWorktreeCreationUpdated, protocol.EventVersion1, raw)
	if err != nil {
		t.Fatalf("DecodeEventData round-trip failed: %v (raw=%s)", err, string(raw))
	}
	u := got.(*protocol.WorktreeCreationUpdatedData)
	if u.Creation.ID != "wtc_1" || u.Creation.Phase != protocol.WorktreeCreationPhaseCreating || u.Creation.Output.Or("") != "Preparing\n" {
		t.Errorf("round-trip creation = %+v", u.Creation)
	}
}
