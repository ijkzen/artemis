package relay

import (
	"crypto/sha256"
	"testing"
)

func TestTicketHash(t *testing.T) {
	ticket := "0123456789abcdefghijklmnopqrstuv"
	want := sha256.Sum256([]byte(ticket))
	if got := TicketHash(ticket); got != want {
		t.Fatalf("TicketHash mismatch: got %x want %x", got, want)
	}
}

func TestTicketHashEncoding(t *testing.T) {
	var raw [32]byte
	for i := range raw {
		raw[i] = byte(i)
	}
	encoded := EncodeHash(raw)
	got, err := DecodeHash(encoded)
	if err != nil {
		t.Fatalf("DecodeHash: %v", err)
	}
	if got != raw {
		t.Fatalf("round trip mismatch: %q -> %x", encoded, got)
	}
	// 32 raw bytes are 43 base64url characters without padding.
	if len(encoded) != 43 {
		t.Fatalf("encoded length %d, want 43", len(encoded))
	}
	for _, bad := range []string{"", "short", "+/2345678901234567890123+/2345678901234567890123", "aaaabbbbccccddddeeeeffffgg"} {
		if _, err := decodeHashString(bad); err == nil {
			t.Fatalf("DecodeHash(%q) accepted a malformed hash", bad)
		}
	}
}

func TestValidRelayID(t *testing.T) {
	valid := "rly_ABCDEFGHIJKLMNOPQRSTUV"
	if !ValidRelayID(valid) {
		t.Fatalf("ValidRelayID(%q) = false, want true", valid)
	}
	for _, bad := range []string{
		"", "rly_", "srv_0123456789abcdefghijklmnopqrstuv", "rly_short",
		"rly_0123456789abcdefghijklmnopqrstuv0", "rly_0123456789abcdefghijklmnopqrst+u",
	} {
		if ValidRelayID(bad) {
			t.Fatalf("ValidRelayID(%q) = true, want false", bad)
		}
	}
}

func TestValidGrantID(t *testing.T) {
	if !ValidGrantID("grt_0123456789abcdef") {
		t.Fatal("ValidGrantID rejected a well-formed grant ID")
	}
	for _, bad := range []string{"", "grt_", "dev_0123456789", "grt_0123456789abcdef!", "grt_short"} {
		if ValidGrantID(bad) {
			t.Fatalf("ValidGrantID(%q) = true, want false", bad)
		}
	}
}
