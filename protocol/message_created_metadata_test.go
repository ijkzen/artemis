package protocol_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// Lazy instruction metadata and description are additive: legacy payloads
// decode with zero values and ordinary prompts keep their old JSON encoding.
func TestMessageCreatedInstructionMetadataCompatibility(t *testing.T) {
	t.Parallel()

	legacy := []byte(`{"messageID":"msg_1","role":"user","text":"hi","notice":"synthetic"}`)
	decoded, err := protocol.DecodeEventData(protocol.EventMessageCreated, protocol.EventVersion1, legacy)
	if err != nil {
		t.Fatalf("decode legacy message.created: %v", err)
	}
	created := decoded.(*protocol.MessageCreatedData)
	if created.Metadata != nil || created.Description != "" {
		t.Errorf("legacy fields = %s / %q, want zero values", created.Metadata, created.Description)
	}

	plain, err := json.Marshal(protocol.MessageCreatedData{MessageID: "msg_2", Role: protocol.MessageRoleUser, Text: "hello"})
	if err != nil {
		t.Fatalf("marshal plain message: %v", err)
	}
	if bytes.Contains(plain, []byte(`"metadata"`)) || bytes.Contains(plain, []byte(`"description"`)) {
		t.Errorf("plain message gained optional keys: %s", plain)
	}

	full := protocol.MessageCreatedData{
		MessageID: "msg_3", Role: protocol.MessageRoleUser, Text: "body",
		Notice: protocol.MessageNoticeSynthetic, Description: "Loaded sub/AGENTS.md",
		Metadata: json.RawMessage(`{"instruction":{"paths":["/ws/sub/AGENTS.md"]}}`),
	}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal full message: %v", err)
	}
	roundTrip, err := protocol.DecodeEventData(protocol.EventMessageCreated, protocol.EventVersion1, raw)
	if err != nil {
		t.Fatalf("decode full message: %v", err)
	}
	got := roundTrip.(*protocol.MessageCreatedData)
	if got.Description != full.Description || !bytes.Equal(got.Metadata, full.Metadata) {
		t.Errorf("round trip = %+v / %s, want metadata and description preserved", got, got.Metadata)
	}
}
