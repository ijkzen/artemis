package clientcore

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/clientkit"
)

func TestRedactSSHTextRemovesSecretsANSIAndControlRuns(t *testing.T) {
	t.Parallel()
	secret := "password-canary-123456"
	raw := "\x1b[31merror\x1b[0m bad auth " + secret + "\x1b]0;window title\x07\x07\nnext line\u202e" + strings.Repeat("x", 900)
	got := redactSSHText(raw, []string{secret})
	if strings.Contains(got, secret) {
		t.Fatalf("secret leaked in redacted text: %q", got)
	}
	if strings.Contains(got, "\x1b") || strings.ContainsRune(got, '\u202e') || strings.Contains(got, "window title") {
		t.Fatalf("escape sequence or bidi control survived: %q", got)
	}
	if !strings.Contains(got, "[redacted]") || !utf8.ValidString(got) {
		t.Fatalf("missing redaction marker or invalid UTF-8: %q", got)
	}
	if len([]rune(got)) > 513 {
		t.Fatalf("redacted output unbounded: %d runes", len([]rune(got)))
	}
}

func TestBootstrapOutputSurvivesOversizedAndForgedLines(t *testing.T) {
	t.Parallel()
	b := newBootstrapOutput()
	// One 2 MiB line before the real FACT line must be discarded without
	// blocking the writer or swallowing subsequent real lines.
	chunk := make([]byte, 256*1024)
	for i := range chunk {
		chunk[i] = 'A'
	}
	for i := 0; i < 8; i++ {
		if n, err := b.Write(chunk); err != nil || n != len(chunk) {
			t.Fatalf("writer backpressured oversized input: n=%d err=%v", n, err)
		}
	}
	_, _ = b.Write([]byte("\nFACT os 44617277696e\nFACT port 34303936\n"))
	facts, _, code, _ := b.result()
	if facts["os"] != "Darwin" || facts["port"] != "4096" || code != "" {
		t.Fatalf("real hex facts lost after oversized line: %+v code=%s", facts, code)
	}
	_, _ = b.Write([]byte("\nARTEMIS_ERROR OS_UNSUPPORTED 44617277696e\nFACT os 4c696e7578\n"))
	facts, _, code, detail := b.result()
	if code != "OS_UNSUPPORTED" || detail != "Darwin" {
		t.Fatalf("terminal error marker not parsed: code=%q detail=%q", code, detail)
	}
	if facts["os"] != "Darwin" {
		t.Fatalf("post-error forged fact overwrote verified fact: %+v", facts)
	}
}

func TestSSHSpecConvenienceFormsAndRelayInviteRoundTrip(t *testing.T) {
	t.Parallel()
	spec, err := ValidateSSHSpec(SSHConnectSpec{
		Host: "ubuntu@[2001:db8::10]:2222", Port: 22, Password: "pw",
	})
	if err != nil {
		t.Fatalf("ValidateSSHSpec user@ipv6: %v", err)
	}
	if spec.Host != "2001:db8::10" || spec.Port != 2222 || spec.User != "ubuntu" || spec.ServerPort != 4096 {
		t.Fatalf("normalized spec mismatch: %+v", spec)
	}
	direct, err := SSHDirectCandidate(spec, 4096)
	if err != nil || direct != "https://[2001:db8::10]:4096" {
		t.Fatalf("IPv6 direct URL = %q, err=%v", direct, err)
	}
	if _, err := ValidateSSHSpec(SSHConnectSpec{
		Host: "ok.example", Port: 22, User: "u", Password: "pw",
		ExternalHost: "0.0.0.0",
	}); err == nil {
		t.Fatal("wildcard external host was accepted")
	}

	invite, err := FormatSSHRelayInvite("wss://relay.example.com/", "0123456789abcdef-key")
	if err != nil {
		t.Fatalf("FormatSSHRelayInvite: %v", err)
	}
	u, k, err := ParseSSHRelayInput(invite, "ignored")
	if err != nil || u != "wss://relay.example.com" || k != "0123456789abcdef-key" {
		t.Fatalf("invite round trip = %q %q err=%v", u, k, err)
	}
	if _, _, err := ValidateSSHRelayEnrollURL("ws://public.example.com"); err == nil {
		t.Fatal("non-loopback ws:// enrollment URL accepted")
	}
	if _, _, err := ParseSSHRelayInput("artemis://pair?version=3", ""); err == nil {
		t.Fatal("pair link accepted as relay invite")
	}
}

// TestPairRetryDecisionPreservesPinAndSingleUseCodeInvariants protects two
// security boundaries: certificate pin mismatches and definitive 4xx refusals
// never retry, and a claim never retries an ambiguous failure that could have
// already consumed the single-use code.
func TestPairRetryDecisionPreservesPinAndSingleUseCodeInvariants(t *testing.T) {
	t.Parallel()
	pinErr := &clientkit.PinMismatchError{Expected: "sha256:a", Actual: "sha256:b"}
	for _, claimOnly := range []bool{false, true} {
		if ok, _ := pairRetryDecision(pinErr, claimOnly); ok {
			t.Fatalf("pin mismatch must never retry (claimOnly=%v)", claimOnly)
		}
		for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict, http.StatusNotFound} {
			err := &clientkit.APIError{Status: status, Code: "pairing_code_invalid"}
			if ok, _ := pairRetryDecision(err, claimOnly); ok {
				t.Fatalf("status %d must never retry (claimOnly=%v)", status, claimOnly)
			}
		}
	}

	unavailable := &clientkit.APIError{Status: http.StatusServiceUnavailable, Code: "pairing_relay_unavailable"}
	if ok, _ := pairRetryDecision(unavailable, true); !ok {
		t.Fatal("claim must retry pairing_relay_unavailable (code provably unredeemed)")
	}
	tunnelDown := &clientkit.RelayError{Status: http.StatusServiceUnavailable, Code: "tunnel_down"}
	if ok, _ := pairRetryDecision(tunnelDown, true); !ok {
		t.Fatal("claim must retry stream-open refusal before request reached server")
	}
	// Ambiguous claim failures (HTTP 500 or dropped connection after send) must not retry.
	for _, err := range []error{
		&clientkit.APIError{Status: http.StatusInternalServerError, Code: "internal"},
		io.EOF,
	} {
		if ok, _ := pairRetryDecision(err, true); ok {
			t.Fatalf("ambiguous claim error %v must not retry", err)
		}
		if ok, _ := pairRetryDecision(err, false); !ok {
			t.Fatalf("mint/probe transient error %v should retry", err)
		}
	}
}

func TestSSHClaimDeviceNameBoundsAutoDerivedHostname(t *testing.T) {
	t.Parallel()
	// Protects the invariant that the auto-derived default device name never
	// exceeds the server's 64-rune pairing limit even for long or multi-byte
	// hostnames, which would otherwise fail pairing with pairing_name_too_long.
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain hostname", in: "studio.local", want: "studio.local"},
		{name: "localhost omitted", in: " localhost ", want: ""},
		{name: "long ascii trimmed to 64 runes", in: strings.Repeat("a", 90), want: strings.Repeat("a", 64)},
		{name: "multibyte hostname counted in runes not bytes", in: strings.Repeat("宿", 80), want: strings.Repeat("宿", 64)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := sshClaimDeviceName(clientkit.DeviceInfo{Hostname: tc.in})
			if got != tc.want {
				t.Fatalf("sshClaimDeviceName(%q) = %q (len %d), want %q (len %d)", tc.in, got, len([]rune(got)), tc.want, len([]rune(tc.want)))
			}
			if !utf8.ValidString(got) || len([]rune(got)) > sshPairDeviceNameLimit {
				t.Fatalf("device name invalid UTF-8 or over limit: %q runes=%d", got, len([]rune(got)))
			}
		})
	}
	// A cut landing after a space must still leave a trimmed name.
	padded := strings.Repeat("x", 63) + " more hostname text"
	if got := sshClaimDeviceName(clientkit.DeviceInfo{Hostname: padded}); strings.TrimSpace(got) != got || len([]rune(got)) > 63 {
		t.Fatalf("boundary space not trimmed: %q", got)
	}
}
