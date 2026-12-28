package ui

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// Not t.Parallel() in tests that call NewDesktop: NewDesktop writes the
// package-level notifyLogPath and t.Setenv mutates process env, matching
// quit_internal_test.go's convention.

// The desktop's default TokenStore is one shared private 0600 JSON file
// beside registry.json: device tokens, relay tickets, and remembered relay
// enrollment keys persist across shell restarts without touching the OS
// keychain, and none of them leaks into registry.json.
func TestDesktopDefaultSecretsLiveInPrivateFileAndSurviveRestart(t *testing.T) {
	t.Setenv(clientcore.SecretsFileEnv, "")

	dir := t.TempDir()
	regPath := filepath.Join(dir, "registry.json")
	savePath := filepath.Join(dir, "savestate.json")

	d1, err := NewDesktop(DesktopConfig{RegistryPath: regPath, SaveStatePath: savePath})
	if err != nil {
		t.Fatalf("NewDesktop d1: %v", err)
	}
	store1 := d1.secrets()
	if store1 == nil || store1 != d1.secrets() {
		t.Fatal("d.secrets() must return the one shared store instance on every call")
	}

	ctx := context.Background()
	serverID := "sha256:desktop-secret-test-server"
	const (
		deviceToken  = "dt-canary-8f1c2d3e4b5a69788796a5b4c3d2e1f0"
		relayTicket  = "rt-canary-11223344556677889900aabbccddeeff"
		enrollSecret = "enroll-canary-ffeeddccbbaa998877665544332211"
	)
	tokenSource := clientcore.TokenSourceFor(store1, serverID)
	if err := store1.Put(serverID, deviceToken); err != nil {
		t.Fatalf("Put device token: %v", err)
	}
	if got, err := tokenSource.Token(ctx); err != nil || got != deviceToken {
		t.Fatalf("TokenSource after Put = %q, %v; want %q", got, err, deviceToken)
	}
	if err := clientcore.StoreRelayTicket(store1, serverID, relayTicket); err != nil {
		t.Fatalf("StoreRelayTicket: %v", err)
	}
	enrollKey := clientcore.SSHRelayEnrollStoreKey("wss://relay.example.test")
	if err := store1.Put(enrollKey, enrollSecret); err != nil {
		t.Fatalf("Put enrollment key: %v", err)
	}

	secretsPath := filepath.Join(dir, "secrets.json")
	info, err := os.Stat(secretsPath)
	if err != nil {
		t.Fatalf("stat desktop secrets file: %v", err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("desktop secrets file is not a regular file: %v", info.Mode())
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Errorf("desktop secrets file mode = %o, want 600", perm)
	}

	rawSecrets, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatalf("read desktop secrets file: %v", err)
	}
	var onDisk map[string]string
	if err := json.Unmarshal(rawSecrets, &onDisk); err != nil {
		t.Fatalf("decode desktop secrets file: %v", err)
	}
	// All three key namespaces share one map without colliding: device token
	// at serverID, relay ticket at serverID+suffix, enrollment at relay-enroll-*.
	if onDisk[serverID] != deviceToken ||
		onDisk[serverID+clientcore.RelaySecretSuffix] != relayTicket ||
		onDisk[enrollKey] != enrollSecret || len(onDisk) != 3 {
		t.Fatalf("desktop secrets file keys/values mismatch: %+v", onDisk)
	}

	rawRegistry, err := os.ReadFile(regPath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read registry: %v", err)
	}
	for _, secret := range []string{deviceToken, relayTicket, enrollSecret} {
		if strings.Contains(string(rawRegistry), secret) {
			t.Errorf("registry.json leaked a secret value: %s", secret)
		}
	}

	// Simulate a desktop restart with a brand-new Desktop over the same files.
	d2, err := NewDesktop(DesktopConfig{RegistryPath: regPath, SaveStatePath: savePath})
	if err != nil {
		t.Fatalf("NewDesktop d2: %v", err)
	}
	if got, err := clientcore.TokenSourceFor(d2.secrets(), serverID).Token(ctx); err != nil || got != deviceToken {
		t.Fatalf("device token after restart = %q, %v; want %q", got, err, deviceToken)
	}
	if ticket, ok := clientcore.RelayTicketFor(d2.secrets(), serverID); !ok || ticket != relayTicket {
		t.Fatalf("relay ticket after restart = %q/%v, want %q", ticket, ok, relayTicket)
	}
	if got, ok := d2.secrets().Get(enrollKey); !ok || got != enrollSecret {
		t.Fatalf("enrollment key after restart = %q/%v, want %q", got, ok, enrollSecret)
	}

	// Deleting one server on d2 drops its token and ticket only, and the
	// already-open d1 sees the same file state.
	if err := d2.secrets().Delete(serverID); err != nil {
		t.Fatalf("Delete device token: %v", err)
	}
	if err := clientcore.DeleteRelayTicket(d2.secrets(), serverID); err != nil {
		t.Fatalf("DeleteRelayTicket: %v", err)
	}
	if _, ok := store1.Get(serverID); ok {
		t.Error("deleted device token still readable from d1")
	}
	if _, ok := clientcore.RelayTicketFor(store1, serverID); ok {
		t.Error("deleted relay ticket still readable from d1")
	}
	if got, ok := store1.Get(enrollKey); !ok || got != enrollSecret {
		t.Errorf("unrelated enrollment key lost after server delete: %q/%v", got, ok)
	}
}

// Explicit config injection wins over ARTEMIS_SECRETS_FILE, and
// ARTEMIS_SECRETS_FILE wins over the default <registry dir>/secrets.json.
func TestDesktopSecretsPrecedenceInjectionThenEnvThenDefaultFile(t *testing.T) {
	dir := t.TempDir()
	overridePath := filepath.Join(dir, "env-override.json")
	t.Setenv(clientcore.SecretsFileEnv, overridePath)

	regDir := filepath.Join(dir, "desktop")
	regPath := filepath.Join(regDir, "registry.json")
	savePath := filepath.Join(regDir, "savestate.json")

	dEnv, err := NewDesktop(DesktopConfig{RegistryPath: regPath, SaveStatePath: savePath})
	if err != nil {
		t.Fatalf("NewDesktop with env override: %v", err)
	}
	if err := dEnv.secrets().Put("srv_env", "env-token"); err != nil {
		t.Fatalf("Put via env store: %v", err)
	}
	if raw, err := os.ReadFile(overridePath); err != nil || !strings.Contains(string(raw), "env-token") {
		t.Fatalf("env override file did not receive token: err=%v raw=%s", err, raw)
	}
	if _, err := os.Stat(filepath.Join(regDir, "secrets.json")); !os.IsNotExist(err) {
		t.Errorf("default secrets.json created despite ARTEMIS_SECRETS_FILE: %v", err)
	}

	injected := &countingTokenStore{values: map[string]string{}}
	dInj, err := NewDesktop(DesktopConfig{
		RegistryPath:  regPath,
		SaveStatePath: savePath,
		Secrets:       injected,
	})
	if err != nil {
		t.Fatalf("NewDesktop with injected store: %v", err)
	}
	if dInj.secrets() != clientcore.TokenStore(injected) {
		t.Fatal("d.secrets() did not return the injected TokenStore")
	}
	if err := dInj.secrets().Put("srv_inj", "injected-token"); err != nil {
		t.Fatal(err)
	}
	if injected.puts != 1 || injected.values["srv_inj"] != "injected-token" {
		t.Fatalf("injected store not used: puts=%d values=%v", injected.puts, injected.values)
	}
}

type countingTokenStore struct {
	values map[string]string
	puts   int
}

func (s *countingTokenStore) Get(key string) (string, bool) {
	v, ok := s.values[key]
	return v, ok
}

func (s *countingTokenStore) Put(key, value string) error {
	s.puts++
	s.values[key] = value
	return nil
}

func (s *countingTokenStore) Delete(key string) error {
	delete(s.values, key)
	return nil
}

// No non-test file in the desktop shell package may reference mygo.Secrets
// in executable code (AST selector mygo.Secrets, comments excluded). Desktop
// tokens live only in clientcore.TokenStore (ADR-0029); bringing keychain
// access back would reintroduce per-CDHash SecurityAgent prompts at startup.
func TestDesktopShellCodeNeverReferencesMygoSecrets(t *testing.T) {
	t.Parallel()

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read internal/ui directory: %v", err)
	}
	fset := token.NewFileSet()
	scanned := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		alias := ""
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err == nil && path == "github.com/egoist/mygo" {
				if imp.Name != nil {
					alias = imp.Name.Name
				} else {
					alias = "mygo"
				}
			}
		}
		if alias == "" || alias == "_" || alias == "." {
			continue
		}
		scanned++
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if ok && id.Name == alias && sel.Sel.Name == "Secrets" {
				t.Errorf("%s: %s.Secrets referenced in desktop code; desktop must never touch the OS keychain (ADR-0029)", name, alias)
			}
			return true
		})
	}
	if scanned == 0 {
		t.Fatal("guard scanned zero desktop files importing mygo; check guard placement")
	}
}
