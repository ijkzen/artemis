package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// TestRelayInitPrintsStanzasAndPersistsTheRelayID is the acceptance shape:
// the command prints the server stanza and the relay enrollment entry, and a
// second run prints the same stable relay ID.
func TestRelayInitPrintsStanzasAndPersistsTheRelayID(t *testing.T) {
	dir := t.TempDir()

	code, output := captureStdout(t, func() int {
		return run([]string{"relay", "init", "--state-dir", dir,
			"--url", "wss://relay.example.com", "--name", "home-mac", "--json"})
	})
	if code != 0 {
		t.Fatalf("relay init exit = %d; output:\n%s", code, output)
	}
	first := decodeRelayInit(t, output)
	if first.Server.URL != "wss://relay.example.com" {
		t.Errorf("server stanza url = %q", first.Server.URL)
	}
	if !relayproto.ValidRelayID(first.Server.RelayID) || first.Server.RelayID != first.Enrollment.RelayID {
		t.Errorf("relay ids %q / %q are not the same stable rly_ id",
			first.Server.RelayID, first.Enrollment.RelayID)
	}
	if first.Server.Token == "" || len(first.Server.Token) != 43 || strings.ContainsAny(first.Server.Token, "+/=") {
		t.Errorf("server token = %q, want 32 base64url bytes", first.Server.Token)
	}
	if first.Server.Name != "home-mac" || first.Server.PairLink != "auto" {
		t.Errorf("server stanza name/pair_link = %q/%q", first.Server.Name, first.Server.PairLink)
	}
	sum := sha256.Sum256([]byte(first.Server.Token))
	if want := "sha256:" + hex.EncodeToString(sum[:]); first.Enrollment.TokenHash != want {
		t.Errorf("token_hash = %q, want the sha256 of the token %q", first.Enrollment.TokenHash, want)
	}

	// The identity persisted in the state directory is 0600: the token is a
	// credential the operator reprints, never a world-readable file. Windows
	// reports mode bits without Unix permissions.
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(filepath.Join(dir, "relay.json")); err != nil {
			t.Fatalf("stat relay.json: %v", err)
		} else if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("relay.json mode = %o, want 600", perm)
		}
	}

	code, output = captureStdout(t, func() int {
		return run([]string{"relay", "init", "--state-dir", dir,
			"--url", "wss://relay.example.com", "--name", "home-mac", "--json"})
	})
	if code != 0 {
		t.Fatalf("second relay init exit = %d; output:\n%s", code, output)
	}
	second := decodeRelayInit(t, output)
	if second.Server.RelayID != first.Server.RelayID {
		t.Errorf("relay id changed across runs: %q then %q",
			first.Server.RelayID, second.Server.RelayID)
	}
	if second.Server.Token != first.Server.Token {
		t.Error("the relay token changed across runs; stanzas would disagree")
	}
}

// TestRelayInitRejectsABadURL keeps an operator from pasting a stanza the
// server would refuse.
func TestRelayInitRejectsABadURL(t *testing.T) {
	dir := t.TempDir()
	code, output := captureStdout(t, func() int {
		return run([]string{"relay", "init", "--state-dir", dir,
			"--url", "http://relay.example.com", "--json"})
	})
	if code != 2 {
		t.Fatalf("bad url exit = %d, want 2; output:\n%s", code, output)
	}
}

// TestRelayInitRequiresAURL: without the relay's public URL there is no
// server stanza to print.
func TestRelayInitRequiresAURL(t *testing.T) {
	dir := t.TempDir()
	code, output := captureStdout(t, func() int {
		return run([]string{"relay", "init", "--state-dir", dir, "--json"})
	})
	if code != 2 {
		t.Fatalf("missing url exit = %d, want 2; output:\n%s", code, output)
	}
}

func decodeRelayInit(t *testing.T, output string) relayInitOutput {
	t.Helper()
	start := strings.IndexByte(output, '{')
	if start < 0 {
		t.Fatalf("relay init printed no JSON:\n%s", output)
	}
	var parsed relayInitOutput
	if err := json.Unmarshal([]byte(output[start:]), &parsed); err != nil {
		t.Fatalf("decode relay init output: %v\n%s", err, output)
	}
	if parsed.Version != 1 {
		t.Errorf("output version = %d, want 1", parsed.Version)
	}
	return parsed
}
