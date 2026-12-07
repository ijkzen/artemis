package clientcore

import (
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// TestParsePinRoundTrip checks the pin helper against the protocol's own
// canonical form: a valid fingerprint parses to the digest FormatFingerprint
// renders back, and every malformed shape is refused.
func TestParsePinRoundTrip(t *testing.T) {
	sum := [32]byte{0x01, 0x23, 0x45}
	canonical := protocol.FormatFingerprint(sum)
	pin, err := ParsePin(canonical)
	if err != nil {
		t.Fatalf("ParsePin(%q): %v", canonical, err)
	}
	if pin != sum {
		t.Errorf("ParsePin = %v, want %v", pin, sum)
	}

	for _, bad := range []string{
		"",
		"01",
		"sha256:0123",
		"sha256:" + string(make([]byte, 0)) + "zz",
		"md5:0000000000000000000000000000000000000000000000000000000000000000",
		"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789ABCDEF",
	} {
		if _, err := ParsePin(bad); err == nil {
			t.Errorf("ParsePin(%q) accepted a malformed fingerprint", bad)
		}
	}
}
