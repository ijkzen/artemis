package credential_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/secret"
	"github.com/ijkzen/artemis/internal/state"
)

// newTestStore opens a credential store over a fresh state database.
func newTestStore(t *testing.T) *credential.Store {
	t.Helper()
	stateStore, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = stateStore.Close() })
	store, err := credential.New(credential.Options{State: stateStore})
	if err != nil {
		t.Fatalf("credential.New: %v", err)
	}
	return store
}

func mustKey(t *testing.T, scope, id string) credential.Key {
	t.Helper()
	key, err := credential.NewKey(scope, id)
	if err != nil {
		t.Fatalf("NewKey(%s, %s): %v", scope, id, err)
	}
	return key
}

// TestNewKeyValidatesTheShape protects the identifiers the API accepts: the
// two scopes and a bounded [A-Za-z0-9._-] ID.
func TestNewKeyValidatesTheShape(t *testing.T) {
	t.Parallel()

	valid := []struct{ scope, id string }{
		{"providers", "openai"},
		{"mcp", "github"},
		{"providers", "a.b_c-d"},
		{"providers", "A1"},
	}
	for _, tc := range valid {
		if _, err := credential.NewKey(tc.scope, tc.id); err != nil {
			t.Errorf("NewKey(%q, %q): %v", tc.scope, tc.id, err)
		}
	}
	invalid := []struct{ scope, id string }{
		{"sessions", "openai"},
		{"", "openai"},
		{"providers", ""},
		{"providers", "-leading"},
		{"providers", "with/slash"},
		{"providers", strings.Repeat("a", 65)},
		{"providers", "space here"},
	}
	for _, tc := range invalid {
		if _, err := credential.NewKey(tc.scope, tc.id); !errors.Is(err, credential.ErrInvalidKey) {
			t.Errorf("NewKey(%q, %q) = %v, want ErrInvalidKey", tc.scope, tc.id, err)
		}
	}
}

// TestStoreRoundTrip protects the store's read, replace, and delete semantics
// over the state database.
func TestStoreRoundTrip(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newTestStore(t)
	key := mustKey(t, "providers", "openai")

	if _, err := store.Get(ctx, key); !errors.Is(err, credential.ErrNotFound) {
		t.Fatalf("Get on an empty store = %v, want ErrNotFound", err)
	}
	if err := store.Set(ctx, key, secret.New("sk-first")); err != nil {
		t.Fatalf("Set: %v", err)
	}
	value, err := store.Get(ctx, key)
	if err != nil || value.Value() != "sk-first" {
		t.Fatalf("Get = %q, %v; want sk-first", value.Value(), err)
	}
	if err := store.Set(ctx, key, secret.New("sk-second")); err != nil {
		t.Fatalf("Set (replace): %v", err)
	}
	if value, _ := store.Get(ctx, key); value.Value() != "sk-second" {
		t.Fatalf("replaced value = %q, want sk-second", value.Value())
	}
	if names, err := store.Known(ctx, credential.ScopeProviders); err != nil || len(names) != 1 || names[0] != "openai" {
		t.Fatalf("Known = %v, %v; want [openai]", names, err)
	}

	if err := store.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Get(ctx, key); !errors.Is(err, credential.ErrNotFound) {
		t.Errorf("Get after Delete = %v, want ErrNotFound", err)
	}
	if err := store.Delete(ctx, key); !errors.Is(err, credential.ErrNotFound) {
		t.Errorf("second Delete = %v, want ErrNotFound", err)
	}
}

// TestStoreRejectsInvalidValues protects the bounds the wire schema also
// enforces: non-empty and at most MaxValueBytes.
func TestStoreRejectsInvalidValues(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newTestStore(t)
	key := mustKey(t, "providers", "openai")

	if err := store.Set(ctx, key, secret.Secret{}); !errors.Is(err, credential.ErrInvalidValue) {
		t.Errorf("Set(empty) = %v, want ErrInvalidValue", err)
	}
	oversized := secret.New(strings.Repeat("a", credential.MaxValueBytes+1))
	if err := store.Set(ctx, key, oversized); !errors.Is(err, credential.ErrInvalidValue) {
		t.Errorf("Set(oversized) = %v, want ErrInvalidValue", err)
	}
	largest := secret.New(strings.Repeat("a", credential.MaxValueBytes))
	if err := store.Set(ctx, key, largest); err != nil {
		t.Errorf("Set(MaxValueBytes) = %v, want nil", err)
	}
}

// TestStoreRejectsInvalidKeys protects the store against a zero or malformed
// key, which the API cannot pass but internal callers could.
func TestStoreRejectsInvalidKeys(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newTestStore(t)
	if _, err := store.Get(ctx, credential.Key{}); !errors.Is(err, credential.ErrInvalidKey) {
		t.Errorf("Get(zero key) = %v, want ErrInvalidKey", err)
	}
	if err := store.Set(ctx, credential.Key{}, secret.New("v")); !errors.Is(err, credential.ErrInvalidKey) {
		t.Errorf("Set(zero key) = %v, want ErrInvalidKey", err)
	}
	if err := store.Delete(ctx, credential.Key{}); !errors.Is(err, credential.ErrInvalidKey) {
		t.Errorf("Delete(zero key) = %v, want ErrInvalidKey", err)
	}
}

// TestStoreWithoutAStateDatabaseIsUnavailable protects the API's 503 path: a
// store built without a database, and a nil receiver, report ErrUnavailable.
func TestStoreWithoutAStateDatabaseIsUnavailable(t *testing.T) {
	t.Parallel()

	if _, err := credential.New(credential.Options{}); !errors.Is(err, credential.ErrUnavailable) {
		t.Fatalf("New without a state database = %v, want ErrUnavailable", err)
	}
	var nilStore *credential.Store
	ctx := context.Background()
	key := mustKey(t, "providers", "openai")
	if _, err := nilStore.Get(ctx, key); !errors.Is(err, credential.ErrUnavailable) {
		t.Errorf("nil Get = %v, want ErrUnavailable", err)
	}
	if err := nilStore.Set(ctx, key, secret.New("v")); !errors.Is(err, credential.ErrUnavailable) {
		t.Errorf("nil Set = %v, want ErrUnavailable", err)
	}
	if err := nilStore.Delete(ctx, key); !errors.Is(err, credential.ErrUnavailable) {
		t.Errorf("nil Delete = %v, want ErrUnavailable", err)
	}
	if _, err := nilStore.Known(ctx, credential.ScopeProviders); !errors.Is(err, credential.ErrUnavailable) {
		t.Errorf("nil Known = %v, want ErrUnavailable", err)
	}
}

// TestStoreSurvivesAReopen protects the restart path: a fresh store over the
// same database sees the value without any process-local state.
func TestStoreSurvivesAReopen(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	stateStore, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	first, err := credential.New(credential.Options{State: stateStore})
	if err != nil {
		t.Fatalf("credential.New: %v", err)
	}
	key := mustKey(t, "providers", "anthropic")
	if err := first.Set(ctx, key, secret.New("sk-restart")); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := stateStore.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen state: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	second, err := credential.New(credential.Options{State: reopened})
	if err != nil {
		t.Fatalf("credential.New (reopen): %v", err)
	}
	value, err := second.Get(ctx, key)
	if err != nil || value.Value() != "sk-restart" {
		t.Fatalf("Get after reopen = %q, %v", value.Value(), err)
	}
	names, err := second.Known(ctx, credential.ScopeProviders)
	if err != nil || len(names) != 1 || names[0] != "anthropic" {
		t.Fatalf("Known after reopen = %v, %v", names, err)
	}
}

// TestStoreKnownIsSortedAndScoped protects the orphan purge's input: IDs come
// from one scope, sorted, and never include the other scope's rows.
func TestStoreKnownIsSortedAndScoped(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newTestStore(t)
	for _, id := range []string{"zeta", "alpha", "mike"} {
		if err := store.Set(ctx, mustKey(t, "providers", id), secret.New("v-"+id)); err != nil {
			t.Fatalf("Set(%s): %v", id, err)
		}
	}
	if err := store.Set(ctx, mustKey(t, "mcp", "github"), secret.New("v")); err != nil {
		t.Fatalf("Set(mcp): %v", err)
	}
	names, err := store.Known(ctx, credential.ScopeProviders)
	if err != nil {
		t.Fatalf("Known: %v", err)
	}
	want := []string{"alpha", "mike", "zeta"}
	if len(names) != len(want) {
		t.Fatalf("Known = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("Known = %v, want %v", names, want)
		}
	}
	mcpNames, err := store.Known(ctx, credential.ScopeMCP)
	if err != nil || len(mcpNames) != 1 || mcpNames[0] != "github" {
		t.Fatalf("Known(mcp) = %v, %v", mcpNames, err)
	}
}

// TestStoreNeverLogsTheValue protects the redaction boundary: the store's own
// debug logging never carries a credential.
func TestStoreNeverLogsTheValue(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	stateStore, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = stateStore.Close() })
	store, err := credential.New(credential.Options{State: stateStore, Logger: logger})
	if err != nil {
		t.Fatalf("credential.New: %v", err)
	}
	const canary = "sk-log-canary-0123456789"
	key := mustKey(t, "providers", "openai")
	if err := store.Set(context.Background(), key, secret.New(canary)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if _, err := store.Get(context.Background(), key); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if strings.Contains(logs.String(), canary) {
		t.Fatalf("the store logged the value: %s", logs.String())
	}
}
