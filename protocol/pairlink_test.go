package protocol

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

// testCode is a well-formed 32-byte base64url code without padding (43
// characters).
const testCode = "0123456789abcdefghij0123456789abcdefghij012"

func TestFormatPairLink(t *testing.T) {
	t.Parallel()

	payload := PairingPayload{
		Version:       PairLinkVersion,
		Endpoint:      "https://127.0.0.1:8443",
		Code:          testCode,
		Fingerprint:   "sha256:" + strings.Repeat("ab", 32),
		ProtocolMajor: 1,
	}
	link, err := FormatPairLink(payload)
	if err != nil {
		t.Fatalf("FormatPairLink: %v", err)
	}
	if !strings.HasPrefix(link, "artemis://pair?") {
		t.Fatalf("link = %q, want the artemis://pair scheme", link)
	}
	if got := strings.Count(link, "&") + 1; got != 5 {
		t.Errorf("link carries %d fields, want 5: %q", got, link)
	}
	for _, field := range []string{"version=1", "endpoint=https%3A%2F%2F127.0.0.1%3A8443", "code=" + testCode, "fingerprint=sha256%3A" + strings.Repeat("ab", 32), "protocol=1"} {
		if !strings.Contains(link, field) {
			t.Errorf("link %q misses %q", link, field)
		}
	}
}

func TestFormatPairLinkRejectsInvalid(t *testing.T) {
	t.Parallel()

	valid := PairingPayload{
		Version:       PairLinkVersion,
		Endpoint:      "https://127.0.0.1:8443",
		Code:          testCode,
		Fingerprint:   "sha256:" + strings.Repeat("ab", 32),
		ProtocolMajor: 1,
	}
	for name, mutate := range map[string]func(*PairingPayload){
		"bad code":        func(p *PairingPayload) { p.Code = "short" },
		"bad fingerprint": func(p *PairingPayload) { p.Fingerprint = "md5:deadbeef" },
		"bad major":       func(p *PairingPayload) { p.ProtocolMajor = 0 },
		"bad version":     func(p *PairingPayload) { p.Version = 2 },
		"http remote":     func(p *PairingPayload) { p.Endpoint = "http://example.com:8443" },
		"no endpoint":     func(p *PairingPayload) { p.Endpoint = "" },
		"query endpoint":  func(p *PairingPayload) { p.Endpoint = "https://a.b/?x=1" },
	} {
		payload := valid
		mutate(&payload)
		if _, err := FormatPairLink(payload); err == nil {
			t.Errorf("%s: FormatPairLink accepted an invalid payload", name)
		}
	}
}

func TestParsePairLink(t *testing.T) {
	t.Parallel()

	valid, err := FormatPairLink(PairingPayload{
		Version:       PairLinkVersion,
		Endpoint:      "https://192.168.1.10:8443",
		Code:          testCode,
		Fingerprint:   "sha256:" + strings.Repeat("cd", 32),
		ProtocolMajor: 1,
	})
	if err != nil {
		t.Fatalf("FormatPairLink: %v", err)
	}
	payload, err := ParsePairLink(valid)
	if err != nil {
		t.Fatalf("ParsePairLink: %v", err)
	}
	if payload.Version != 1 || payload.Code != testCode || payload.ProtocolMajor != 1 {
		t.Errorf("payload = %+v", payload)
	}
	if payload.Endpoint != "https://192.168.1.10:8443" {
		t.Errorf("Endpoint = %q", payload.Endpoint)
	}
	if payload.Fingerprint != "sha256:"+strings.Repeat("cd", 32) {
		t.Errorf("Fingerprint = %q", payload.Fingerprint)
	}
}

func TestParsePairLinkRejectsPlainHTTP(t *testing.T) {
	t.Parallel()

	// The pinned sha256: fingerprint the payload carries can only refer to an
	// https listener: the server always speaks TLS (TLS 1.3 minimum, pin
	// enforced in VerifyConnection). A plain-HTTP endpoint — loopback
	// included — names a connection the pin protects nothing on, so it is
	// never accepted.
	for _, endpoint := range []string{
		"http://127.0.0.1:8080",
		"http://localhost:8080",
		"http://[::1]:8080",
		"http://example.com:8080",
	} {
		payload := PairingPayload{
			Version:       PairLinkVersion,
			Endpoint:      endpoint,
			Code:          testCode,
			Fingerprint:   "sha256:" + strings.Repeat("ab", 32),
			ProtocolMajor: 1,
		}
		if _, err := FormatPairLink(payload); err == nil {
			t.Errorf("FormatPairLink accepted plain HTTP endpoint %q", endpoint)
		}
		link := "artemis://pair?version=1&endpoint=" + url.QueryEscape(endpoint) +
			"&code=" + testCode + "&fingerprint=sha256%3A" + strings.Repeat("ab", 32) + "&protocol=1"
		if _, err := ParsePairLink(link); !errors.Is(err, ErrPairLinkInvalid) {
			t.Errorf("ParsePairLink accepted plain HTTP endpoint %q: %v", endpoint, err)
		}
	}
}

func TestParsePairLinkRejectsInvalid(t *testing.T) {
	t.Parallel()

	valid, err := FormatPairLink(PairingPayload{
		Version:       PairLinkVersion,
		Endpoint:      "https://127.0.0.1:8443",
		Code:          testCode,
		Fingerprint:   "sha256:" + strings.Repeat("ab", 32),
		ProtocolMajor: 1,
	})
	if err != nil {
		t.Fatalf("FormatPairLink: %v", err)
	}

	invalid := map[string]string{
		"other scheme":    strings.Replace(valid, "artemis://", "https://", 1),
		"other host":      strings.Replace(valid, "artemis://pair", "artemis://unpair", 1),
		"missing field":   strings.Replace(valid, "&fingerprint=sha256%3A"+strings.Repeat("ab", 32), "", 1),
		"extra field":     strings.Replace(valid, "artemis://pair?", "artemis://pair?x=1&", 1),
		"duplicate field": strings.Replace(valid, "artemis://pair?", "artemis://pair?code=abc&", 1),
		"fragment":        valid + "#more",
		"empty":           "",
		"trailing path":   strings.Replace(valid, "artemis://pair?", "artemis://pair/x?", 1),
	}
	for name, link := range invalid {
		if _, err := ParsePairLink(link); err == nil {
			t.Errorf("%s: ParsePairLink accepted %q", name, link)
		}
	}

	// A payload whose endpoint, fingerprint, or protocol is unusable fails
	// after the shape checks.
	payload, err := ParsePairLink(valid)
	if err != nil {
		t.Fatalf("ParsePairLink: %v", err)
	}
	payload.Fingerprint = "md5:deadbeef"
	if _, err := ParsePairLink(strings.Replace(valid, "sha256%3A"+strings.Repeat("ab", 32), "md5%3Adeadbeef", 1)); err == nil {
		t.Error("ParsePairLink accepted a non-canonical fingerprint")
	}
	if payload.ProtocolMajor <= 0 {
		t.Error("test payload lost its protocol major")
	}
}
