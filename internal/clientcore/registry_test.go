package clientcore_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// serverID is the canonical certificate fingerprint of one paired server:
// the stable identity the registry is keyed by.
var serverID = protocol.FormatFingerprint([32]byte{0x11})

// entry builds a fully populated registry entry.
func entry(id, endpoint string) clientcore.ServerEntry {
	return clientcore.ServerEntry{
		ID:         id,
		Name:       "home lab",
		Endpoint:   endpoint,
		Pin:        id,
		DeviceID:   protocol.ID("dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc"),
		DeviceName: "desk",
		Link:       protocol.ServerLinkKindDirect,
	}
}

func TestRegistryRoundTripsEntries(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "registry.json")
	registry, err := clientcore.OpenRegistry(path)
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}

	first := entry(serverID, "https://192.0.2.10:7443")
	if err := registry.Put(first); err != nil {
		t.Fatalf("Put: %v", err)
	}
	second := entry(protocol.FormatFingerprint([32]byte{0x22}), "wss://relay.example.com")
	second.Link = protocol.ServerLinkKindRelay
	second.RelayID = "rly_ABCDEFGHIJKLMNOPQRSTUV"
	second.LastWorkspace = protocol.ID("ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc")
	second.LastSession = protocol.ID("ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc")
	if err := registry.Put(second); err != nil {
		t.Fatalf("Put: %v", err)
	}

	got, ok := registry.Get(serverID)
	if !ok {
		t.Fatal("Get lost the first entry")
	}
	if got != first {
		t.Errorf("Get = %+v, want %+v", got, first)
	}
	servers := registry.Servers()
	if len(servers) != 2 || servers[0].ID != serverID || servers[1].ID != second.ID {
		t.Errorf("Servers = %+v, want both entries in insertion order", servers)
	}

	// The file on disk carries the same registry.
	reloaded, err := clientcore.OpenRegistry(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if reloadedServers := reloaded.Servers(); len(reloadedServers) != 2 || reloadedServers[1] != second {
		t.Errorf("reloaded servers = %+v, want the two entries", reloadedServers)
	}

	if err := registry.Remove(serverID); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, ok := registry.Get(serverID); ok {
		t.Error("Get found a removed entry")
	}
	if len(registry.Servers()) != 1 {
		t.Errorf("Servers = %+v, want one entry", registry.Servers())
	}
}

// TestRegistryKeysByStableServerID: the same server identity replaces its
// entry, so a changed endpoint does not duplicate the server.
func TestRegistryKeysByStableServerID(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "registry.json")
	registry, err := clientcore.OpenRegistry(path)
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	if err := registry.Put(entry(serverID, "https://192.0.2.10:7443")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	moved := entry(serverID, "https://artemis.example.net:7443")
	if err := registry.Put(moved); err != nil {
		t.Fatalf("Put moved: %v", err)
	}

	servers := registry.Servers()
	if len(servers) != 1 {
		t.Fatalf("Servers = %+v, want the single entry replaced by ID", servers)
	}
	if servers[0].Endpoint != moved.Endpoint {
		t.Errorf("endpoint = %s, want the new one", servers[0].Endpoint)
	}
}

// TestRegistryWriteIsAtomic: a failed write never clobbers the previous
// registry, and a successful one leaves a 0600 file.
func TestRegistryWriteIsAtomic(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "registry.json")
	registry, err := clientcore.OpenRegistry(path)
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	if err := registry.Put(entry(serverID, "https://192.0.2.10:7443")); err != nil {
		t.Fatalf("Put: %v", err)
	}

	// Remove the owner's write bit so the temp file cannot be created; the
	// previous registry must survive untouched. Windows has no such write-bit
	// refusal for an administrator-owned directory.
	if runtime.GOOS != "windows" {
		readonly := filepath.Join(dir, "readonly")
		if err := os.Mkdir(readonly, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(readonly, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(readonly, 0o700) })
		other, err := clientcore.OpenRegistry(filepath.Join(readonly, "registry.json"))
		if err != nil {
			t.Fatalf("OpenRegistry readonly: %v", err)
		}
		if err := other.Put(entry(serverID, "https://192.0.2.10:7443")); err == nil {
			t.Fatal("Put into an unwritable directory succeeded")
		}
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if mode := info.Mode().Perm(); runtime.GOOS != "windows" && mode != 0o600 {
		t.Errorf("registry file mode = %o, want 600", mode)
	}
	survived, err := clientcore.OpenRegistry(path)
	if err != nil {
		t.Fatalf("the previous registry did not survive: %v", err)
	}
	if got, ok := survived.Get(serverID); !ok || got.Endpoint != "https://192.0.2.10:7443" {
		t.Errorf("survived entry = %+v, want the original", got)
	}
}

// TestRegistryStoresNoTokens: the registry never serializes a token or any
// conversation state; tokens live in the injected secret store.
func TestRegistryStoresNoTokens(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "registry.json")
	registry, err := clientcore.OpenRegistry(path)
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	full := entry(serverID, "https://192.0.2.10:7443")
	full.LastWorkspace = protocol.ID("ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc")
	full.LastSession = protocol.ID("ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc")
	if err := registry.Put(full); err != nil {
		t.Fatalf("Put: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	text := strings.ToLower(string(data))
	for _, forbidden := range []string{"token", "message", "draft", "scroll", "conversation"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("registry file contains %q:\n%s", forbidden, data)
		}
	}

	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if version, ok := document["version"].(float64); !ok || version != 1 {
		t.Errorf("document version = %v, want 1", document["version"])
	}
}

// TestRegistryRefusesUnknownVersions: a file this build does not understand
// fails closed instead of dropping the user's servers.
func TestRegistryRefusesUnknownVersions(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "registry.json")
	future := []byte(`{"version":2,"servers":[]}`)
	if err := os.WriteFile(path, future, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := clientcore.OpenRegistry(path); err == nil {
		t.Fatal("OpenRegistry accepted a registry of version 2")
	}

	broken := []byte(`{"version":1,"servers":[`)
	if err := os.WriteFile(path, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := clientcore.OpenRegistry(path); err == nil {
		t.Fatal("OpenRegistry accepted a broken file")
	}

	// A missing file starts an empty registry.
	empty, err := clientcore.OpenRegistry(filepath.Join(dir, "absent.json"))
	if err != nil {
		t.Fatalf("OpenRegistry absent: %v", err)
	}
	if len(empty.Servers()) != 0 {
		t.Errorf("absent registry = %+v, want empty", empty.Servers())
	}
}

// TestRegistryPutValidates: an entry without an identity or a canonical pin
// is refused rather than stored half-formed.
func TestRegistryPutValidates(t *testing.T) {
	t.Parallel()

	registry, err := clientcore.OpenRegistry(filepath.Join(t.TempDir(), "registry.json"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}

	nameless := entry("", "https://192.0.2.10:7443")
	if err := registry.Put(nameless); !errors.Is(err, clientcore.ErrRegistryEntryInvalid) {
		t.Errorf("Put without an ID = %v, want ErrRegistryEntryInvalid", err)
	}
	badPin := entry(serverID, "https://192.0.2.10:7443")
	badPin.Pin = "not-a-fingerprint"
	if err := registry.Put(badPin); !errors.Is(err, clientcore.ErrRegistryEntryInvalid) {
		t.Errorf("Put with a broken pin = %v, want ErrRegistryEntryInvalid", err)
	}
	wrongLink := entry(serverID, "https://192.0.2.10:7443")
	wrongLink.Link = "sneaky"
	if err := registry.Put(wrongLink); !errors.Is(err, clientcore.ErrRegistryEntryInvalid) {
		t.Errorf("Put with an unknown link = %v, want ErrRegistryEntryInvalid", err)
	}
}

// memoryTokens is an injected secret store.
type memoryTokens map[string]string

func (t memoryTokens) Get(serverID string) (string, bool) {
	token, ok := t[serverID]
	return token, ok
}

func (t memoryTokens) Put(serverID, token string) error {
	t[serverID] = token
	return nil
}

func (t memoryTokens) Delete(serverID string) error {
	delete(t, serverID)
	return nil
}

// TestTokenSourceFor: the adapter serves the stored token and refuses a
// missing one — a missing secret means re-pair.
func TestTokenSourceFor(t *testing.T) {
	t.Parallel()

	tokens := memoryTokens{serverID: "tok_secret"}
	source := clientcore.TokenSourceFor(tokens, serverID)
	token, err := source.Token(context.Background())
	if err != nil || token != "tok_secret" {
		t.Fatalf("Token = (%q, %v), want the stored token", token, err)
	}

	absent := clientcore.TokenSourceFor(tokens, protocol.FormatFingerprint([32]byte{0x33}))
	if _, err := absent.Token(context.Background()); err == nil {
		t.Fatal("a missing secret yielded a token; it must fail so the app can re-pair")
	}
}

// TestRegistryCreatesItsDirectoryOnFirstRun: a fresh phone install has no
// config layout at all, and nothing else creates it there — the pairing
// must not depend on another write having made the directory first (the
// desktop gets its directory from its preferences write; the mobile app
// has none).
func TestRegistryCreatesItsDirectoryOnFirstRun(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "artemis", "mobile", "registry.json")
	registry, err := clientcore.OpenRegistry(path)
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	first := entry(serverID, "https://192.0.2.10:7443")
	if err := registry.Put(first); err != nil {
		t.Fatalf("Put: %v", err)
	}
	reloaded, err := clientcore.OpenRegistry(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got, ok := reloaded.Get(serverID); !ok || got != first {
		t.Errorf("Get after reopen = (%+v, %v), want the stored entry", got, ok)
	}
}
