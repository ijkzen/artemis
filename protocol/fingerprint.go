package protocol

import "regexp"

// fingerprintPattern is the canonical SHA-256 certificate fingerprint form
// carried in pairing payloads and GET /meta.
var fingerprintPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ValidFingerprint reports whether s is a canonical sha256: fingerprint.
func ValidFingerprint(s string) bool {
	return fingerprintPattern.MatchString(s)
}
