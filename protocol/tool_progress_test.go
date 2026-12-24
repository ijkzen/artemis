package protocol_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// Invariant: session.tool.progress is a version-1 transient event type that
// decodes ToolProgressData and rejects unknown versions like other events.
func TestToolProgressEventDataContract(t *testing.T) {
	t.Parallel()

	decoded, err := protocol.DecodeEventData(protocol.EventToolProgress, protocol.EventVersion1,
		[]byte(`{"toolCallID":"call_1","tool":"shell","messageID":"msg_1","phase":"status","delta":"hi","metadata":{"shellID":"job_1"},"extra":true}`))
	if err != nil {
		t.Fatalf("DecodeEventData: %v", err)
	}
	data, ok := decoded.(*protocol.ToolProgressData)
	if !ok {
		t.Fatalf("decoded type = %T, want *protocol.ToolProgressData", decoded)
	}
	if data.ToolCallID != "call_1" || data.Tool != "shell" || data.MessageID != "msg_1" ||
		data.Phase != "status" || data.Delta != "hi" || string(data.Metadata) != `{"shellID":"job_1"}` {
		t.Errorf("decoded payload = %+v", data)
	}

	// Metadata-only status progress marshals without delta; phase/delta omitempty.
	raw, err := json.Marshal(protocol.ToolProgressData{
		ToolCallID: "call_2", Tool: "subagent", Phase: "status", Metadata: json.RawMessage(`{"sessionID":"ses_c"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"toolCallID":"call_2","tool":"subagent","phase":"status","metadata":{"sessionID":"ses_c"}}` {
		t.Errorf("marshaled minimal progress = %s", raw)
	}

	if !protocol.UnknownEventVersion(protocol.EventToolProgress, protocol.EventVersion1+1) {
		t.Error("version 2 of session.tool.progress must report unknown version")
	}
	if _, err := protocol.DecodeEventData(protocol.EventToolProgress, 2, []byte(`{}`)); !errors.Is(err, protocol.ErrUnknownEventVersion) {
		t.Errorf("version 2 decode error = %v, want ErrUnknownEventVersion", err)
	}
}
