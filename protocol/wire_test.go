package protocol_test

import (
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
