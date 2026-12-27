package clientcore

import (
	"strings"
	"testing"
	"unicode/utf8"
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
