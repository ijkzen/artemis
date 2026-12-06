package credential_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/secret"
)

const (
	canary         = "sk-canary-0123456789abcdef"
	otherCanary    = "sk-canary-fedcba9876543210"
	testPassphrase = "correct horse battery staple"
	// testPassphraseEnv names an environment variable no real deployment sets,
	// so a developer's own passphrase cannot change a file-store test.
	testPassphraseEnv = "ARTEMIS_TEST_SECRETS_PASSPHRASE"
)

func TestNewKeyValidatesScopeAndID(t *testing.T) {
	t.Parallel()

	valid := []struct{ scope, id, name string }{
		{"providers", "openai", "providers/openai"},
		{"providers", "openai-compatible", "providers/openai-compatible"},
		{"mcp", "github", "mcp/github"},
		{"mcp", "my_server.1", "mcp/my_server.1"},
	}
	for _, tc := range valid {
		key, err := credential.NewKey(tc.scope, tc.id)
		if err != nil {
			t.Errorf("NewKey(%q, %q): %v", tc.scope, tc.id, err)
			continue
		}
		if got := key.Name(); got != tc.name {
			t.Errorf("Name() = %q, want %q", got, tc.name)
		}
		if got := string(key.Scope()); got != tc.scope || key.ID() != tc.id {
			t.Errorf("Key = %q/%q, want %q/%q", key.Scope(), key.ID(), tc.scope, tc.id)
		}
	}

	invalid := []struct{ scope, id string }{
		{"", "openai"},
		{"providers", ""},
		{"providers", "../openai"},
		{"providers", "open ai"},
		{"providers", "openai/extra"},
		{"providers", "-openai"},
		{"providers", strings.Repeat("a", 65)},
		{"other", "openai"},
	}
	for _, tc := range invalid {
		if _, err := credential.NewKey(tc.scope, tc.id); err == nil {
			t.Errorf("NewKey(%q, %q) accepted an invalid key", tc.scope, tc.id)
		}
	}

	var zero credential.Key
	if !zero.IsZero() {
		t.Error("zero Key is not zero")
	}
}

func TestStoreUsesKeychainByDefault(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "credentials.age")
	keychain := newFakeKeychain()
	store, err := credential.New(context.Background(), credential.Options{
		Path:             path,
		Keychain:         keychain,
		PassphraseEnv:    testPassphraseEnv,
		ScryptWorkFactor: 10,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got, want := store.Backend(), "keychain"; got != want {
		t.Fatalf("Backend = %q, want %q", got, want)
	}
	key := mustKey(t, "providers", "openai")

	if err := store.Set(context.Background(), key, secret.New(canary)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got := keychain.get("artemis", "providers/openai"); got != canary {
		t.Errorf("keychain value = %q, want the stored secret", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("age file exists after a keychain write: %v", err)
	}

	got, err := store.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Value() != canary {
		t.Error("Get returned a different secret")
	}

	if err := store.Delete(context.Background(), key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Get(context.Background(), key); !errors.Is(err, credential.ErrNotFound) {
		t.Fatalf("Get after Delete = %v, want ErrNotFound", err)
	}
}

func TestStoreFallsBackToAnAgeFileWhenTheKeychainIsUnavailable(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.age")
	keychain := newFakeKeychain()
	keychain.unavailable = true
	passphraseFile := writePassphraseFile(t, testPassphrase)
	store, err := credential.New(context.Background(), credential.Options{
		Path:             path,
		Keychain:         keychain,
		PassphraseEnv:    testPassphraseEnv,
		PassphraseFile:   passphraseFile,
		ScryptWorkFactor: 10,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got, want := store.Backend(), "file"; got != want {
		t.Fatalf("Backend = %q, want %q", got, want)
	}
	key := mustKey(t, "mcp", "github")
	if err := store.Set(context.Background(), key, secret.New(canary)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if len(keychain.snapshot()) != 0 {
		t.Error("fallback store wrote to the keychain")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read age file: %v", err)
	}
	if bytes.Contains(raw, []byte(canary)) {
		t.Fatal("age file contains the plaintext secret")
	}
	if bytes.Contains(raw, []byte(testPassphrase)) {
		t.Fatal("age file contains the passphrase")
	}

	// A fresh store with the same passphrase reads the value back.
	reopened, err := credential.New(context.Background(), credential.Options{
		Path:             path,
		Mode:             credential.ModeFile,
		PassphraseEnv:    testPassphraseEnv,
		PassphraseFile:   passphraseFile,
		ScryptWorkFactor: 10,
	})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, err := reopened.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("Get after reopen: %v", err)
	}
	if got.Value() != canary {
		t.Error("Get after reopen returned a different secret")
	}

	if err := reopened.Delete(context.Background(), key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := reopened.Get(context.Background(), key); !errors.Is(err, credential.ErrNotFound) {
		t.Fatalf("Get after Delete = %v, want ErrNotFound", err)
	}
}

func TestFileStoreUsesTheEnvironmentPassphrase(t *testing.T) {
	t.Setenv(credential.PassphraseEnv, testPassphrase)

	path := filepath.Join(t.TempDir(), "credentials.age")
	store, err := credential.New(context.Background(), credential.Options{
		Path:             path,
		Mode:             credential.ModeFile,
		ScryptWorkFactor: 10,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	key := mustKey(t, "providers", "openai")
	if err := store.Set(context.Background(), key, secret.New(canary)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got, err := store.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Value() != canary {
		t.Error("Get returned a different secret")
	}
}

func TestFileStoreRequiresAPassphrase(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "credentials.age")
	store, err := credential.New(context.Background(), credential.Options{
		Path:             path,
		Mode:             credential.ModeFile,
		PassphraseEnv:    testPassphraseEnv,
		ScryptWorkFactor: 10,
	})
	if store != nil {
		t.Fatal("New returned a store without a passphrase")
	}
	if !errors.Is(err, credential.ErrUnavailable) {
		t.Fatalf("New error = %v, want ErrUnavailable", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("New created a file without a passphrase: %v", err)
	}
}

func TestAutoModeWithoutKeychainOrPassphraseIsUnavailable(t *testing.T) {
	t.Parallel()

	keychain := newFakeKeychain()
	keychain.unavailable = true
	store, err := credential.New(context.Background(), credential.Options{
		Path:          filepath.Join(t.TempDir(), "credentials.age"),
		Keychain:      keychain,
		PassphraseEnv: testPassphraseEnv,
	})
	if store != nil {
		t.Fatal("New returned a store without a usable backend")
	}
	if !errors.Is(err, credential.ErrUnavailable) {
		t.Fatalf("New error = %v, want ErrUnavailable", err)
	}
}

func TestKeychainModeDoesNotFallBackToAFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "credentials.age")
	keychain := newFakeKeychain()
	keychain.unavailable = true
	store, err := credential.New(context.Background(), credential.Options{
		Path:           path,
		Mode:           credential.ModeKeychain,
		Keychain:       keychain,
		PassphraseFile: writePassphraseFile(t, testPassphrase),
	})
	if store != nil {
		t.Fatal("New returned a store with an unavailable keychain")
	}
	if !errors.Is(err, credential.ErrUnavailable) {
		t.Fatalf("New error = %v, want ErrUnavailable", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("New created a fallback file in keychain mode: %v", err)
	}
}

func TestPassphraseFileMustBePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not model Unix permission bits")
	}
	t.Parallel()

	path := filepath.Join(t.TempDir(), "credentials.age")
	passphraseFile := writePassphraseFile(t, testPassphrase)
	if err := os.Chmod(passphraseFile, 0o644); err != nil {
		t.Fatalf("chmod passphrase file: %v", err)
	}
	store, err := credential.New(context.Background(), credential.Options{
		Path:             path,
		Mode:             credential.ModeFile,
		PassphraseEnv:    testPassphraseEnv,
		PassphraseFile:   passphraseFile,
		ScryptWorkFactor: 10,
	})
	if store != nil {
		t.Fatal("New accepted a group-readable passphrase file")
	}
	if !errors.Is(err, credential.ErrUnavailable) {
		t.Fatalf("New error = %v, want ErrUnavailable", err)
	}
}

func TestFileStoreWrongPassphraseFailsClosedWithoutLeaking(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "credentials.age")
	key := mustKey(t, "providers", "openai")
	store, err := credential.New(context.Background(), credential.Options{
		Path:             path,
		Mode:             credential.ModeFile,
		PassphraseEnv:    testPassphraseEnv,
		PassphraseFile:   writePassphraseFile(t, testPassphrase),
		ScryptWorkFactor: 10,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := store.Set(context.Background(), key, secret.New(canary)); err != nil {
		t.Fatalf("Set: %v", err)
	}

	const wrong = "wrong horse battery staple"
	var logs bytes.Buffer
	wrongStore, err := credential.New(context.Background(), credential.Options{
		Path:             path,
		Mode:             credential.ModeFile,
		PassphraseEnv:    testPassphraseEnv,
		PassphraseFile:   writePassphraseFile(t, wrong),
		ScryptWorkFactor: 10,
		Logger:           slog.New(slog.NewJSONHandler(&logs, nil)),
	})
	if err != nil {
		t.Fatalf("New with the wrong passphrase: %v", err)
	}
	_, err = wrongStore.Get(context.Background(), key)
	if !errors.Is(err, credential.ErrUnavailable) {
		t.Fatalf("Get error = %v, want ErrUnavailable", err)
	}
	for _, text := range []string{err.Error(), logs.String()} {
		for _, forbidden := range []string{testPassphrase, wrong, canary} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("wrong-passphrase path leaked %q: %s", forbidden, text)
			}
		}
	}
}

func TestFileStoreFailedWriteKeepsTheOldValue(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not model Unix permission bits")
	}
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.age")
	store, err := credential.New(context.Background(), credential.Options{
		Path:             path,
		Mode:             credential.ModeFile,
		PassphraseEnv:    testPassphraseEnv,
		PassphraseFile:   writePassphraseFile(t, testPassphrase),
		ScryptWorkFactor: 10,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	key := mustKey(t, "providers", "openai")
	if err := store.Set(context.Background(), key, secret.New(canary)); err != nil {
		t.Fatalf("Set: %v", err)
	}

	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod state dir: %v", err)
	}
	err = store.Set(context.Background(), key, secret.New(otherCanary))
	if err == nil {
		t.Fatal("Set succeeded in a read-only directory")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("restore state dir: %v", err)
	}
	got, err := store.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("Get after failed write: %v", err)
	}
	if got.Value() != canary {
		t.Fatalf("Get after failed write = %q, want the old value", got.Value())
	}
}

func TestStoreRejectsInvalidValues(t *testing.T) {
	t.Parallel()

	keychain := newFakeKeychain()
	store, err := credential.New(context.Background(), credential.Options{
		Path:     filepath.Join(t.TempDir(), "credentials.age"),
		Keychain: keychain,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	key := mustKey(t, "providers", "openai")

	if err := store.Set(context.Background(), key, secret.New("")); err == nil {
		t.Error("Set accepted an empty secret")
	}
	oversized := secret.New(strings.Repeat("a", credential.MaxValueBytes+1))
	if err := store.Set(context.Background(), key, oversized); err == nil {
		t.Error("Set accepted an oversized secret")
	}
	if len(keychain.snapshot()) != 0 {
		t.Error("invalid values reached the keychain")
	}
	if err := store.Set(context.Background(), credential.Key{}, secret.New(canary)); err == nil {
		t.Error("Set accepted a zero key")
	}
}

func TestStoreDoesNotLogValues(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	keychain := newFakeKeychain()
	store, err := credential.New(context.Background(), credential.Options{
		Path:     filepath.Join(t.TempDir(), "credentials.age"),
		Keychain: keychain,
		Logger:   slog.New(slog.NewJSONHandler(&logs, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	key := mustKey(t, "providers", "openai")
	ctx := context.Background()
	if err := store.Set(ctx, key, secret.New(canary)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if _, err := store.Get(ctx, key); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if err := store.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if strings.Contains(logs.String(), canary) {
		t.Fatalf("store logs leaked the secret: %s", logs.String())
	}
}

func TestFileStoreCreatesPrivateFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not model Unix permission bits")
	}
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "nested")
	path := filepath.Join(dir, "credentials.age")
	store, err := credential.New(context.Background(), credential.Options{
		Path:             path,
		Mode:             credential.ModeFile,
		PassphraseEnv:    testPassphraseEnv,
		PassphraseFile:   writePassphraseFile(t, testPassphrase),
		ScryptWorkFactor: 10,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := store.Set(context.Background(), mustKey(t, "providers", "openai"), secret.New(canary)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	for _, entry := range []struct {
		path string
		want os.FileMode
	}{{dir, 0o700}, {path, 0o600}} {
		info, err := os.Stat(entry.path)
		if err != nil {
			t.Fatalf("stat %s: %v", entry.path, err)
		}
		if got := info.Mode().Perm(); got != entry.want {
			t.Errorf("%s mode = %o, want %o", entry.path, got, entry.want)
		}
	}
}

func mustKey(t *testing.T, scope, id string) credential.Key {
	t.Helper()
	key, err := credential.NewKey(scope, id)
	if err != nil {
		t.Fatalf("NewKey(%q, %q): %v", scope, id, err)
	}
	return key
}

func writePassphraseFile(t *testing.T, passphrase string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "passphrase")
	if err := os.WriteFile(path, []byte(passphrase+"\n"), 0o600); err != nil {
		t.Fatalf("write passphrase file: %v", err)
	}
	return path
}

// fakeKeychain is the Keychain seam: it records the items a store writes and
// can report the backend as unavailable, as on a host without a secret
// service.
type fakeKeychain struct {
	mu          sync.Mutex
	items       map[string]string
	unavailable bool
}

func newFakeKeychain() *fakeKeychain {
	return &fakeKeychain{items: make(map[string]string)}
}

func (f *fakeKeychain) Available(context.Context) error {
	if f.unavailable {
		return credential.ErrUnavailable
	}
	return nil
}

func (f *fakeKeychain) Get(_ context.Context, service, account string) (secret.Secret, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	value, ok := f.items[service+"/"+account]
	if !ok {
		return secret.Secret{}, credential.ErrNotFound
	}
	return secret.New(value), nil
}

func (f *fakeKeychain) Set(_ context.Context, service, account string, value secret.Secret) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items[service+"/"+account] = value.Value()
	return nil
}

func (f *fakeKeychain) Delete(_ context.Context, service, account string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.items[service+"/"+account]; !ok {
		return credential.ErrNotFound
	}
	delete(f.items, service+"/"+account)
	return nil
}

func (f *fakeKeychain) get(service, account string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.items[service+"/"+account]
}

func (f *fakeKeychain) snapshot() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]string, len(f.items))
	for key, value := range f.items {
		out[key] = value
	}
	return out
}

// TestFileStoreEnumeratesKnownKeysOnOpen proves a fresh store over an existing
// age file reports its keys in Known before any first use, so a restarted
// server sees stored credentials immediately. A keychain without enumeration
// keeps filling on use.
func TestFileStoreEnumeratesKnownKeysOnOpen(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "credentials.age")
	passphraseFile := writePassphraseFile(t, testPassphrase)
	open := func() *credential.Store {
		t.Helper()
		store, err := credential.New(context.Background(), credential.Options{
			Path:             path,
			Mode:             credential.ModeFile,
			PassphraseEnv:    testPassphraseEnv,
			PassphraseFile:   passphraseFile,
			ScryptWorkFactor: 10,
		})
		if err != nil {
			t.Fatalf("credential.New: %v", err)
		}
		return store
	}

	first := open()
	providerKey := mustKey(t, "providers", "anthropic")
	mcpKey := mustKey(t, "mcp", "github")
	if err := first.Set(context.Background(), providerKey, secret.New(canary)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := first.Set(context.Background(), mcpKey, secret.New(otherCanary)); err != nil {
		t.Fatalf("Set: %v", err)
	}

	second := open()
	if got := second.Known(credential.ScopeProviders); len(got) != 1 || got[0] != "anthropic" {
		t.Errorf("Known(providers) = %q, want [anthropic]", got)
	}
	if got := second.Known(credential.ScopeMCP); len(got) != 1 || got[0] != "github" {
		t.Errorf("Known(mcp) = %q, want [github]", got)
	}

	if err := second.Delete(context.Background(), providerKey); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	third := open()
	if got := third.Known(credential.ScopeProviders); len(got) != 0 {
		t.Errorf("Known(providers) after delete = %q, want none", got)
	}
	if got := third.Known(credential.ScopeMCP); len(got) != 1 || got[0] != "github" {
		t.Errorf("Known(mcp) after delete = %q, want [github]", got)
	}

	keychainStore, err := credential.New(context.Background(), credential.Options{
		Mode:     credential.ModeKeychain,
		Keychain: newFakeKeychain(),
	})
	if err != nil {
		t.Fatalf("keychain New: %v", err)
	}
	if got := keychainStore.Known(credential.ScopeProviders); len(got) != 0 {
		t.Errorf("keychain Known before use = %q, want none", got)
	}
	if err := keychainStore.Set(context.Background(), providerKey, secret.New(canary)); err != nil {
		t.Fatalf("keychain Set: %v", err)
	}
	if got := keychainStore.Known(credential.ScopeProviders); len(got) != 1 || got[0] != "anthropic" {
		t.Errorf("keychain Known after Set = %q, want [anthropic]", got)
	}
}

// fakeEnumerableKeychain stands in for a platform keychain whose tooling can
// list the items it holds, such as the macOS dump or the Secret Service
// search. It satisfies the store's optional enumeration seam by name.
type fakeEnumerableKeychain struct {
	*fakeKeychain
}

// Names lists the stored account names. It reads names only, like a real
// keychain enumeration.
func (f *fakeEnumerableKeychain) Names(context.Context) ([]string, error) {
	var names []string
	for key := range f.snapshot() {
		if name, ok := strings.CutPrefix(key, credential.Service+"/"); ok && name != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// TestKeychainStoreEnumeratesKnownKeysOnOpen proves a store over an
// enumerable keychain primes its known index at open, so a restarted server
// sees stored credentials before any first use.
func TestKeychainStoreEnumeratesKnownKeysOnOpen(t *testing.T) {
	t.Parallel()

	keychain := &fakeEnumerableKeychain{newFakeKeychain()}
	open := func() *credential.Store {
		t.Helper()
		store, err := credential.New(context.Background(), credential.Options{
			Mode:     credential.ModeKeychain,
			Keychain: keychain,
		})
		if err != nil {
			t.Fatalf("credential.New: %v", err)
		}
		return store
	}

	first := open()
	providerKey := mustKey(t, "providers", "anthropic")
	mcpKey := mustKey(t, "mcp", "github")
	if err := first.Set(context.Background(), providerKey, secret.New(canary)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := first.Set(context.Background(), mcpKey, secret.New(otherCanary)); err != nil {
		t.Fatalf("Set: %v", err)
	}

	second := open()
	if got := second.Known(credential.ScopeProviders); len(got) != 1 || got[0] != "anthropic" {
		t.Errorf("Known(providers) = %q, want [anthropic]", got)
	}
	if got := second.Known(credential.ScopeMCP); len(got) != 1 || got[0] != "github" {
		t.Errorf("Known(mcp) = %q, want [github]", got)
	}

	if err := second.Delete(context.Background(), providerKey); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	third := open()
	if got := third.Known(credential.ScopeProviders); len(got) != 0 {
		t.Errorf("Known(providers) after delete = %q, want none", got)
	}
	if got := third.Known(credential.ScopeMCP); len(got) != 1 || got[0] != "github" {
		t.Errorf("Known(mcp) after delete = %q, want [github]", got)
	}
}
