package clientcore_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// TestLoadSSHConfigHostsOpenSSHResolution proves Include inline ordering,
// Host context in includes, Match-block exclusion, negated Host exclusions,
// Host * defaults, first-value-wins, Key=value syntax and ~/ expansion.
func TestLoadSSHConfigHostsOpenSSHResolution(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(filepath.Join(sshDir, "conf.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	extra := `Host jump
    HostName 192.0.2.1
    User frominclude
Host inc-only
    HostName = "included.example" # trailing comment
`
	if err := os.WriteFile(filepath.Join(sshDir, "conf.d", "10-extra.conf"), []byte(extra), 0o600); err != nil {
		t.Fatal(err)
	}
	mainCfg := `# main config
Include ~/.ssh/conf.d/*.conf
Host app app2
    HostName=app.internal
    User appuser
    Port 2200
    ProxyJump jump
Host quoted
    IdentityFile "~/keys/special key"
Host jump
    HostName 192.0.2.99
    User shouldNotOverrideInclude
    ProxyJump none
Match user root
    User shouldnotbleed
    ProxyJump shouldnotbleed
Host aftermatch
    HostName after.internal
Host !excluded prod*
    IdentityFile ~/.ssh/special_id
Host excluded
    HostName skip.internal
Host badport
    Port 99999
Host *
    User defaultuser
    Port 2222
    IdentityFile ~/.ssh/id_default
`
	mainPath := filepath.Join(sshDir, "config")
	if err := os.WriteFile(mainPath, []byte(mainCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	entries, err := clientcore.LoadSSHConfigHosts(mainPath, home)
	if err != nil {
		t.Fatalf("LoadSSHConfigHosts: %v", err)
	}
	by := map[string]clientcore.SSHConfigEntry{}
	for _, e := range entries {
		by[e.Alias] = e
	}
	if _, ok := by["inc-only"]; !ok {
		t.Fatalf("included concrete alias missing: %+v", entries)
	}
	if by["inc-only"].HostName != "included.example" || by["inc-only"].User != "defaultuser" || by["inc-only"].Port != 2222 {
		t.Fatalf("included host resolution mismatch: %+v", by["inc-only"])
	}
	jump := by["jump"]
	if jump.HostName != "192.0.2.1" || jump.User != "frominclude" || jump.ProxyJump != "" {
		t.Fatalf("first-value Include rules failed for jump: %+v", jump)
	}
	if jump.IdentityFile != filepath.Join(sshDir, "id_default") {
		t.Fatalf("Host * IdentityFile ~ expansion mismatch: %q", jump.IdentityFile)
	}
	app := by["app"]
	if app.HostName != "app.internal" || app.User != "appuser" || app.Port != 2200 || app.ProxyJump != "jump" {
		t.Fatalf("app alias resolution mismatch: %+v", app)
	}
	if by["quoted"].IdentityFile != filepath.Join(home, "keys", "special key") {
		t.Fatalf("quoted IdentityFile path not preserved: %q", by["quoted"].IdentityFile)
	}
	if _, ok := by["aftermatch"]; !ok || by["aftermatch"].User != "defaultuser" || by["aftermatch"].ProxyJump != "" {
		t.Fatalf("Match block leaked parameters: %+v", by["aftermatch"])
	}
	if _, ok := by["prod"]; ok {
		t.Fatal("wildcard-only prod* alias should not be a dropdown candidate")
	}
	if ex := by["excluded"]; ex.HostName != "skip.internal" || ex.IdentityFile != filepath.Join(sshDir, "id_default") {
		t.Fatalf("negated Host pattern did not exclude block from excluded alias: %+v", ex)
	}
	if _, ok := by["badport"]; ok {
		t.Fatal("alias with out-of-range port was offered")
	}

	missing, err := clientcore.LoadSSHConfigHosts(filepath.Join(home, ".ssh", "absent"), home)
	if err != nil || len(missing) != 0 {
		t.Fatalf("missing config should be empty list without error: %+v err=%v", missing, err)
	}

	hops, err := clientcore.ResolveSSHProxyJump("jump, backup@192.0.2.50:2223", entries)
	if err != nil || len(hops) != 2 {
		t.Fatalf("ResolveSSHProxyJump: hops=%+v err=%v", hops, err)
	}
	if hops[0].Host != "192.0.2.1" || hops[0].User != "frominclude" || hops[0].Port != 2222 ||
		hops[0].IdentityFile != filepath.Join(sshDir, "id_default") {
		t.Fatalf("alias jump hop mismatch: %+v", hops[0])
	}
	if hops[1].Host != "192.0.2.50" || hops[1].Port != 2223 || hops[1].User != "backup" {
		t.Fatalf("explicit jump hop mismatch: %+v", hops[1])
	}
	over, err := clientcore.ResolveSSHProxyJump("admin@jump:2022", entries)
	if err != nil || len(over) != 1 || over[0].User != "admin" || over[0].Port != 2022 || over[0].Host != "192.0.2.1" {
		t.Fatalf("explicit user/port override failed: %+v err=%v", over, err)
	}

	// ProxyCommand spec is refused by validation before network dial.
	_, err = clientcore.ValidateSSHSpec(clientcore.SSHConnectSpec{
		Host: "example.com", Port: 22, User: "u", Password: "pw", ProxyCommand: "nc %h %p",
	})
	var se *clientcore.SSHError
	if !errors.As(err, &se) || se.Kind != clientcore.SSHErrProxyCommand {
		t.Fatalf("ProxyCommand validation error = %v, want proxy_command_unsupported", err)
	}
}

// TestLoadSSHConfigHostsPreservesWindowsIdentityPath proves unquoted and quoted
// Windows IdentityFile paths keep their backslash separators instead of having
// them consumed as shell-style escape characters by the tokenizer.
func TestLoadSSHConfigHostsPreservesWindowsIdentityPath(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := "Host winplain\n  IdentityFile C:\\Users\\deploy\\.ssh\\id_ed25519\n" +
		"Host winquoted\n  IdentityFile \"C:\\Users\\deploy\\my keys\\id deploy\"\n" +
		"Host unixspace\n  IdentityFile ~/.ssh/my\\ key\n"
	configPath := filepath.Join(sshDir, "config")
	if err := os.WriteFile(configPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	entries, err := clientcore.LoadSSHConfigHosts(configPath, home)
	if err != nil {
		t.Fatalf("LoadSSHConfigHosts: %v", err)
	}
	by := map[string]clientcore.SSHConfigEntry{}
	for _, e := range entries {
		by[e.Alias] = e
	}
	wantPlain := `C:\Users\deploy\.ssh\id_ed25519`
	if filepath.IsAbs(wantPlain) {
		wantPlain = filepath.Clean(wantPlain)
	} else {
		wantPlain = filepath.Clean(filepath.Join(home, wantPlain))
	}
	if got := by["winplain"].IdentityFile; got != wantPlain {
		t.Fatalf("unquoted Windows IdentityFile = %q, want %q", got, wantPlain)
	}
	wantQuoted := `C:\Users\deploy\my keys\id deploy`
	if filepath.IsAbs(wantQuoted) {
		wantQuoted = filepath.Clean(wantQuoted)
	} else {
		wantQuoted = filepath.Clean(filepath.Join(home, wantQuoted))
	}
	if got := by["winquoted"].IdentityFile; got != wantQuoted {
		t.Fatalf("quoted Windows IdentityFile = %q, want %q", got, wantQuoted)
	}
	if got, want := by["unixspace"].IdentityFile, filepath.Join(home, ".ssh", "my key"); got != want {
		t.Fatalf("escaped-space IdentityFile = %q, want %q", got, want)
	}
}
