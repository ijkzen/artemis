package protocol_test

import (
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

func TestProtocolVersionContract(t *testing.T) {
	t.Parallel()

	if got, want := protocol.ProtocolVersion, "1.0"; got != want {
		t.Errorf("ProtocolVersion = %q, want %q", got, want)
	}
	if got, want := protocol.MinimumClientVersion, "0.0.0"; got != want {
		t.Errorf("MinimumClientVersion = %q, want %q", got, want)
	}
	if got, want := protocol.EventSchemaVersion, int64(1); got != want {
		t.Errorf("EventSchemaVersion = %d, want %d", got, want)
	}
}

func TestValidID(t *testing.T) {
	t.Parallel()

	const suffix = "0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	prefixes := []string{
		protocol.PrefixWorkspace,
		protocol.PrefixSession,
		protocol.PrefixMessage,
		protocol.PrefixEvent,
		protocol.PrefixPermission,
		protocol.PrefixToolCall,
		protocol.PrefixQuestion,
		protocol.PrefixJob,
		protocol.PrefixPTY,
		protocol.PrefixAttachment,
		protocol.PrefixDevice,
		protocol.PrefixRule,
		protocol.PrefixTodo,
	}
	for _, prefix := range prefixes {
		if !protocol.ValidID(prefix + suffix) {
			t.Errorf("ValidID(%q) = false, want true", prefix+suffix)
		}
	}

	invalid := []string{
		"",
		suffix,
		"xx_" + suffix,
		"WS_" + suffix,
		// UUID version 4, not 7.
		"ws_0192f3a0-7b1c-4d2e-8f3a-123456789abc",
		// Invalid UUID variant.
		"ws_0192f3a0-7b1c-7d2e-cf3a-123456789abc",
		// Truncated UUID.
		"ws_0192f3a0-7b1c-7d2e-8f3a-123456789ab",
		// Uppercase hex.
		"ws_0192F3A0-7B1C-7D2E-8F3A-123456789ABC",
	}
	for _, id := range invalid {
		if protocol.ValidID(id) {
			t.Errorf("ValidID(%q) = true, want false", id)
		}
	}
}
