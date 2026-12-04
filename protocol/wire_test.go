package protocol_test

import (
	"errors"
	"io"
	"testing"

	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/protocol"
)

// Wire schemas stay open so a client ignores fields added by a newer server.
func TestHealthDecodesUnknownFields(t *testing.T) {
	t.Parallel()

	var health protocol.Health
	if err := health.Decode(jx.DecodeBytes([]byte(`{"status":"ok","futureField":true}`))); err != nil {
		t.Fatalf("Health.Decode with unknown field: %v", err)
	}
	if health.Status != protocol.HealthStatusOk {
		t.Errorf("Status = %q, want %q", health.Status, protocol.HealthStatusOk)
	}
}

func TestMetaDecodesUnknownFields(t *testing.T) {
	t.Parallel()

	const payload = `{
		"protocolVersion": "1.0",
		"minClientVersion": "0.1.0",
		"eventSchemaVersion": 1,
		"capabilities": [],
		"serverVersion": "dev",
		"fingerprint": "sha256:abababababababababababababababababababababababababababababababab",
		"futureField": {"nested": true}
	}`
	var meta protocol.Meta
	if err := meta.Decode(jx.DecodeBytes([]byte(payload))); err != nil {
		t.Fatalf("Meta.Decode with unknown field: %v", err)
	}
	if meta.ProtocolVersion != "1.0" {
		t.Errorf("ProtocolVersion = %q, want %q", meta.ProtocolVersion, "1.0")
	}
	if meta.MinClientVersion != "0.1.0" {
		t.Errorf("MinClientVersion = %q, want %q", meta.MinClientVersion, "0.1.0")
	}
}

// An event envelope stays readable whatever a newer server puts in it: the
// envelope's own unknown fields are skipped, and an event type this build has
// never heard of is passed through rather than rejected.
func TestEventEnvelopeDecodesUnknownFieldsAndEventTypes(t *testing.T) {
	t.Parallel()

	const payload = `{
		"id": "evt_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"created": 1700000000000,
		"type": "session.teleported",
		"data": {"futureField": {"nested": [1, 2]}},
		"workspaceID": "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"sessionID": "ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"durable": {"aggregateID": "ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc", "seq": 7, "version": 1},
		"futureField": true
	}`
	var envelope protocol.EventEnvelope
	decoder := jx.DecodeBytes([]byte(payload))
	if err := envelope.Decode(decoder); err != nil {
		t.Fatalf("EventEnvelope.Decode with unknown fields: %v", err)
	}
	if err := decoder.Skip(); !errors.Is(err, io.EOF) {
		t.Errorf("trailing data after the envelope: %v", err)
	}
	if envelope.ID != protocol.ID("evt_0192f3a0-7b1c-7d2e-8f3a-123456789abc") || envelope.Created != 1700000000000 {
		t.Errorf("envelope header = %+v, want the sent id and created", envelope)
	}
	if envelope.Type != "session.teleported" || envelope.WorkspaceID.Value != "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc" ||
		envelope.SessionID.Value != "ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc" {
		t.Errorf("envelope routing = %+v, want the sent type, workspace, and session", envelope)
	}
	if meta, ok := envelope.Durable.Get(); !ok || meta.Seq != 7 || meta.Version != protocol.EventVersion1 {
		t.Errorf("durable meta = %+v, want seq 7 at version 1", envelope.Durable)
	}
	if string(envelope.Data) != `{"futureField": {"nested": [1, 2]}}` {
		t.Errorf("Data = %s, want the payload exactly as sent", envelope.Data)
	}

	// An unknown type is not an error to the envelope decoder; it is an
	// unknown type to the event decoder, which reports it as such.
	if _, err := protocol.DecodeEventData(envelope.Type, protocol.EventVersion1, envelope.Data); !errors.Is(err, protocol.ErrUnknownEventType) {
		t.Errorf("DecodeEventData on an unknown type = %v, want ErrUnknownEventType", err)
	}
	if protocol.UnknownEventVersion(envelope.Type, protocol.EventVersion1) {
		t.Error("UnknownEventVersion on an unknown type = true, want false: clients skip it")
	}
}
