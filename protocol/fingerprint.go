package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
)

// fingerprintPattern is the canonical SHA-256 certificate fingerprint form
// carried in pairing payloads and GET /meta.
var fingerprintPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ValidFingerprint reports whether s is a canonical sha256: fingerprint.
func ValidFingerprint(s string) bool {
	return fingerprintPattern.MatchString(s)
}

// FormatFingerprint renders a certificate digest in the canonical wire form:
// "sha256:" followed by 64 lowercase hex digits.
func FormatFingerprint(sum [32]byte) string {
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ParseFingerprint parses the canonical wire form strictly. Uppercase hex,
// a different algorithm prefix, and non-canonical lengths are rejected.
func ParseFingerprint(s string) ([32]byte, error) {
	var sum [32]byte
	if !ValidFingerprint(s) {
		return sum, fmt.Errorf("invalid certificate fingerprint")
	}
	raw, err := hex.DecodeString(s[len("sha256:"):])
	if err != nil {
		return sum, fmt.Errorf("invalid certificate fingerprint: %w", err)
	}
	copy(sum[:], raw)
	return sum, nil
}

// FingerprintCert returns the canonical fingerprint of a DER-encoded
// certificate.
func FingerprintCert(der []byte) [32]byte {
	return sha256.Sum256(der)
}
