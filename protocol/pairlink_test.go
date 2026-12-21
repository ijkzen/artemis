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
		ServerName:    "build-box",
	}
	link, err := FormatPairLink(payload)
	if err != nil {
		t.Fatalf("FormatPairLink: %v", err)
	}
	if !strings.HasPrefix(link, "artemis://pair?") {
		t.Fatalf("link = %q, want the artemis://pair scheme", link)
	}
	if got := strings.Count(link, "&") + 1; got != 6 {
		t.Errorf("link carries %d fields, want 6: %q", got, link)
	}
	for _, field := range []string{"version=3", "serverName=build-box", "endpoint=https%3A%2F%2F127.0.0.1%3A8443", "code=" + testCode, "fingerprint=sha256%3A" + strings.Repeat("ab", 32), "protocol=1"} {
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
		ServerName:    "build-box",
	}
	for name, mutate := range map[string]func(*PairingPayload){
		"bad code":        func(p *PairingPayload) { p.Code = "short" },
		"bad fingerprint": func(p *PairingPayload) { p.Fingerprint = "md5:deadbeef" },
		"bad major":       func(p *PairingPayload) { p.ProtocolMajor = 0 },
		"bad version":     func(p *PairingPayload) { p.Version = 4 },
		"no server name":  func(p *PairingPayload) { p.ServerName = "  " },
		"v1 with relay": func(p *PairingPayload) {
			p.Version = 1
			p.RelayURL = "wss://relay.example.com"
			p.RelayID = "rly_ABCDEFGHIJKLMNOPQRSTUV"
		},
		"bad relay ID": func(p *PairingPayload) { p.RelayURL = "wss://relay.example.com"; p.RelayID = "not-a-relay-id" },
		"http relay": func(p *PairingPayload) {
			p.RelayURL = "https://relay.example.com"
			p.RelayID = "rly_ABCDEFGHIJKLMNOPQRSTUV"
		},
		"http remote":    func(p *PairingPayload) { p.Endpoint = "http://example.com:8443" },
		"no endpoint":    func(p *PairingPayload) { p.Endpoint = "" },
		"query endpoint": func(p *PairingPayload) { p.Endpoint = "https://a.b/?x=1" },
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
		ServerName:    "build-box",
	})
	if err != nil {
		t.Fatalf("FormatPairLink: %v", err)
	}
	payload, err := ParsePairLink(valid)
	if err != nil {
		t.Fatalf("ParsePairLink: %v", err)
	}
	if payload.Version != PairLinkVersion || payload.Code != testCode || payload.ProtocolMajor != 1 {
		t.Errorf("payload = %+v", payload)
	}
	if payload.ServerName != "build-box" {
		t.Errorf("ServerName = %q, want build-box", payload.ServerName)
	}
	if payload.OverRelay() {
		t.Errorf("a direct payload reports relay: %+v", payload)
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
			ServerName:    "build-box",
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
		ServerName:    "build-box",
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

// TestPairLinkVersion1StillParses proves a version 1 payload — what every
// client before the relay minted — still pairs direct, exactly as it did.
func TestPairLinkVersion1StillParses(t *testing.T) {
	t.Parallel()

	link := "artemis://pair?version=1&endpoint=" + url.QueryEscape("https://127.0.0.1:8443") +
		"&code=" + testCode + "&fingerprint=sha256%3A" + strings.Repeat("ab", 32) + "&protocol=1"
	payload, err := ParsePairLink(link)
	if err != nil {
		t.Fatalf("ParsePairLink: %v", err)
	}
	if payload.Version != 1 || payload.OverRelay() {
		t.Errorf("payload = %+v, want a v1 direct pairing", payload)
	}
}

// TestPairLinkRelayRoundTrip proves a relay pairing's payload carries the
// relay's connection path through format, parse, and back.
func TestPairLinkRelayRoundTrip(t *testing.T) {
	t.Parallel()

	payload := PairingPayload{
		Version:       PairLinkVersion,
		Endpoint:      "https://192.168.1.10:8443",
		Code:          testCode,
		Fingerprint:   "sha256:" + strings.Repeat("cd", 32),
		ProtocolMajor: 1,
		RelayURL:      "wss://relay.example.com",
		RelayID:       "rly_ABCDEFGHIJKLMNOPQRSTUV",
		ServerName:    "build-box",
	}
	link, err := FormatPairLink(payload)
	if err != nil {
		t.Fatalf("FormatPairLink: %v", err)
	}
	if got := strings.Count(link, "&") + 1; got != 9 {
		t.Errorf("relay link carries %d fields, want 9: %q", got, link)
	}
	for _, field := range []string{"relay=1", "relayURL=wss%3A%2F%2Frelay.example.com", "relayID=rly_ABCDEFGHIJKLMNOPQRSTUV"} {
		if !strings.Contains(link, field) {
			t.Errorf("relay link %q misses %q", link, field)
		}
	}
	parsed, err := ParsePairLink(link)
	if err != nil {
		t.Fatalf("ParsePairLink: %v", err)
	}
	if parsed != payload {
		t.Errorf("round trip = %+v, want %+v", parsed, payload)
	}
}

// TestParsePairLinkRejectsBrokenRelay proves a relay payload's extra fields
// stand together: a missing ID, a missing URL, or a relay flag on a version
// 1 payload all fail before any network call.
func TestParsePairLinkRejectsBrokenRelay(t *testing.T) {
	t.Parallel()

	relay, err := FormatPairLink(PairingPayload{
		Version:       PairLinkVersion,
		Endpoint:      "https://127.0.0.1:8443",
		Code:          testCode,
		Fingerprint:   "sha256:" + strings.Repeat("ab", 32),
		ProtocolMajor: 1,
		RelayURL:      "wss://relay.example.com",
		RelayID:       "rly_ABCDEFGHIJKLMNOPQRSTUV",
		ServerName:    "build-box",
	})
	if err != nil {
		t.Fatalf("FormatPairLink: %v", err)
	}
	broken := map[string]string{
		"missing ID":   strings.Replace(relay, "&relayID=rly_ABCDEFGHIJKLMNOPQRSTUV", "", 1),
		"missing URL":  strings.Replace(relay, "&relayURL=wss%3A%2F%2Frelay.example.com", "", 1),
		"missing flag": strings.Replace(relay, "relay=1&", "", 1),
		"plain http":   strings.Replace(relay, "wss%3A%2F%2Frelay.example.com", url.QueryEscape("http://relay.example.com:7000"), 1),
		"relay on v1":  strings.Replace(relay, "version=3", "version=1", 1),
		"partial six":  strings.Replace(relay, "&protocol=1", "&protocol=1&extra=1", 1),
	}
	for name, link := range broken {
		if _, err := ParsePairLink(link); err == nil {
			t.Errorf("%s: ParsePairLink accepted %q", name, link)
		}
	}
}

// TestPairLinkVersion2StillParses proves a version 2 payload — what every
// client before the server name minted, relay fields included — still
// pairs, exactly as it did.
func TestPairLinkVersion2StillParses(t *testing.T) {
	t.Parallel()

	link := "artemis://pair?version=2&endpoint=" + url.QueryEscape("https://127.0.0.1:8443") +
		"&code=" + testCode + "&fingerprint=sha256%3A" + strings.Repeat("ab", 32) +
		"&protocol=1&relay=1&relayURL=" + url.QueryEscape("wss://relay.example.com") +
		"&relayID=rly_ABCDEFGHIJKLMNOPQRSTUV"
	payload, err := ParsePairLink(link)
	if err != nil {
		t.Fatalf("ParsePairLink: %v", err)
	}
	if payload.Version != 2 || !payload.OverRelay() || payload.ServerName != "" {
		t.Errorf("payload = %+v, want a v2 relay pairing without a server name", payload)
	}
}
