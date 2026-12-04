package protocol_test

import (
	"crypto/sha256"
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

func TestFormatFingerprint(t *testing.T) {
	t.Parallel()

	sum := sha256.Sum256([]byte("certificate"))
	// Known-good digest of the input, computed independently with shasum.
	const want = "sha256:03d66dd08835c1ca3f128cceacd1f31ac94163096b20f445ae84285bc0832d72"
	if got := protocol.FormatFingerprint(sum); got != want {
		t.Errorf("FormatFingerprint = %q, want %q", got, want)
	}
}

func TestParseFingerprintRoundTrip(t *testing.T) {
	t.Parallel()

	sum := sha256.Sum256([]byte("server certificate"))
	canonical := protocol.FormatFingerprint(sum)

	parsed, err := protocol.ParseFingerprint(canonical)
	if err != nil {
		t.Fatalf("ParseFingerprint(%q): %v", canonical, err)
	}
	if parsed != sum {
		t.Errorf("ParseFingerprint(%q) = %x, want %x", canonical, parsed, sum)
	}
}

func TestParseFingerprintRejectsMalformed(t *testing.T) {
	t.Parallel()

	valid := protocol.FormatFingerprint(sha256.Sum256([]byte("x")))
	cases := map[string]string{
		"empty":     "",
		"no prefix": valid[len("sha256:"):],
		"uppercase": "sha256:" + "AABBCCDDEEFF00112233445566778899AABBCCDDEEFF00112233445566778899",
		"short":     "sha256:abcd",
		"long":      valid + "00",
		"prefix":    "sha512:" + valid[len("sha256:"):],
		"non-hex":   "sha256:" + "zz" + valid[len("sha256:")+2:],
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := protocol.ParseFingerprint(input); err == nil {
				t.Errorf("ParseFingerprint(%q) succeeded, want error", input)
			}
		})
	}
}
