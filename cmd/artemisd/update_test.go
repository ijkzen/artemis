package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/update"
)

func TestServerAutoUpdateDisableReason(t *testing.T) {
	t.Parallel()
	// Invariant: unattended self-update only runs on standalone Linux release
	// builds with a linked key, writable binary directory, and explicit env
	// opt-outs or desktop-managed child markers respected.
	base := func() []any {
		return []any{"linux", "1.2.3", "pubkey", "", "", "/opt/artemis/artemisd", true}
	}
	type tc struct {
		name string
		idx  int
		val  any
		want bool // enabled
	}
	cases := []tc{
		{"baseline enabled", -1, nil, true},
		{"darwin disabled", 0, "darwin", false},
		{"dev version disabled", 1, "0.0.0-dev+8d263fd", false},
		{"missing key disabled", 2, "", false},
		{"disable env 1", 3, "1", false},
		{"disable env true", 3, "true", false},
		{"managed child disabled", 4, "1", false},
		{"unwritable dir disabled", 6, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			v := base()
			if c.idx >= 0 {
				v[c.idx] = c.val
			}
			reason := serverUpdateDisableReason(
				v[0].(string), v[1].(string), v[2].(string), v[3].(string), v[4].(string), v[5].(string), v[6].(bool),
			)
			if (reason == "") != c.want {
				t.Fatalf("enabled=%v (reason=%q), want enabled=%v", reason == "", reason, c.want)
			}
		})
	}
}

func TestRestartWithStagedBinaryOrdersShutdownSwapExec(t *testing.T) {
	t.Parallel()
	// Invariant: graceful Shutdown completes before the binary is replaced,
	// and execSelf runs with the original argv/env on the executable path.
	// When swap fails, exec still runs against the untouched old binary.
	dir := t.TempDir()
	exe := filepath.Join(dir, "artemisd")
	staged := filepath.Join(dir, "staged-new")
	if err := os.WriteFile(exe, []byte("old-server"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("new-server"), 0o755); err != nil {
		t.Fatal(err)
	}
	var order []string
	sentinel := errors.New("exec replaces image in production; stubbed in test")
	shutdown := func(ctx context.Context) error {
		order = append(order, "shutdown")
		return nil
	}
	execFn := func(path string, args []string, env []string) error {
		order = append(order, "exec")
		if path != exe || len(args) == 0 || len(env) == 0 {
			t.Errorf("unexpected exec args: path=%s args=%v", path, args)
		}
		return sentinel
	}
	err := restartWithStagedBinary(staged, exe, shutdown, execFn)
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected wrapped sentinel exec error, got %v", err)
	}
	if strings.Join(order, ",") != "shutdown,exec" {
		t.Fatalf("call order = %v", order)
	}
	if content, _ := os.ReadFile(exe); string(content) != "new-server" {
		t.Fatalf("exe after restart helper = %q", content)
	}
	if content, _ := os.ReadFile(exe + ".previous"); string(content) != "old-server" {
		t.Fatalf(".previous = %q", content)
	}

	// Swap failure path: missing staged file still re-execs surviving old binary.
	if err := os.WriteFile(exe, []byte("still-old"), 0o755); err != nil {
		t.Fatal(err)
	}
	calledExec := false
	err = restartWithStagedBinary(filepath.Join(dir, "missing"), exe, shutdown, func(string, []string, []string) error {
		calledExec = true
		return sentinel
	})
	if !calledExec {
		t.Fatal("exec was not attempted after failed swap")
	}
	if err == nil || !strings.Contains(err.Error(), "install staged binary") {
		t.Fatalf("expected install failure included in joined error, got %v", err)
	}
	if content, _ := os.ReadFile(exe); string(content) != "still-old" {
		t.Fatalf("old binary damaged by failed swap: %q", content)
	}
}

func TestArtemisdUpdateCommandCheckAndInstall(t *testing.T) {
	t.Parallel()
	// Invariant: `artemisd update --check` never modifies the binary; without
	// --check it verifies and installs a newer binary with .previous backup,
	// and refuses to touch anything when the feed signature is bad.
	pubB, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pubB)
	newBytes := []byte("artemisd v3.2.1 binary payload")
	sum := sha256.Sum256(newBytes)
	m := update.Manifest{
		Schema: update.SchemaVersion, Version: "3.2.1", Tag: "v3.2.1", Channel: "stable", KeyID: update.KeyID(pubB),
		Artifacts: []update.Artifact{update.NewArtifact("linux-"+runtime.GOARCH, "artemisd-3.2.1", int64(len(newBytes)), sum[:], priv)},
	}
	data, sig, err := update.SignManifest(m, priv)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + update.ManifestName:
			_, _ = w.Write(data)
		case "/" + update.SignatureName:
			_, _ = io.WriteString(w, sig)
		default:
			_, _ = w.Write(newBytes)
		}
	}))
	defer srv.Close()
	src := &update.Source{BaseURL: srv.URL, PublicKey: pubB64}

	t.Run("check only leaves binary untouched", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "artemisd")
		if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		code := runUpdateWith([]string{"--check"}, &out, src, exe, "3.2.0")
		if code != 0 || !strings.Contains(out.String(), "newer release is available") {
			t.Fatalf("code=%d out=%s", code, out.String())
		}
		if content, _ := os.ReadFile(exe); string(content) != "old" {
			t.Fatalf("binary modified by --check: %q", content)
		}
	})

	t.Run("up to date does not download", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "artemisd")
		if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if code := runUpdateWith(nil, &out, src, exe, "3.2.1"); code != 0 || !strings.Contains(out.String(), "already up to date") {
			t.Fatalf("code=%d out=%s", code, out.String())
		}
	})

	t.Run("installs new binary with previous backup", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "artemisd")
		if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if code := runUpdateWith(nil, &out, src, exe, "3.2.0"); code != 0 {
			t.Fatalf("install failed code=%d out=%s", code, out.String())
		}
		if content, _ := os.ReadFile(exe); !bytes.Equal(content, newBytes) {
			t.Fatalf("installed bytes mismatch: %q", content)
		}
		if prev, _ := os.ReadFile(exe + ".previous"); string(prev) != "old" {
			t.Fatalf("previous backup = %q", prev)
		}
	})

	t.Run("bad feed signature leaves binary untouched", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "artemisd")
		if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
		badSrc := &update.Source{BaseURL: srv.URL, PublicKey: base64.StdEncoding.EncodeToString(make([]byte, 32))}
		var out bytes.Buffer
		if code := runUpdateWith(nil, &out, badSrc, exe, "3.2.0"); code == 0 {
			t.Fatalf("expected failure for untrusted key, out=%s", out.String())
		}
		if content, _ := os.ReadFile(exe); string(content) != "old" {
			t.Fatalf("binary modified on bad feed signature: %q", content)
		}
	})
}
