package state_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/state"
)

func openCredentialsTestStore(t *testing.T) *state.Store {
	t.Helper()
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestCredentialsRoundTrip protects the plaintext credential rows (ADR-0013):
// one row per scope and ID, an upsert that keeps created_ms, and a miss that
// is not an error.
func TestCredentialsRoundTrip(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openCredentialsTestStore(t)

	if _, found, err := store.GetCredential(ctx, "providers", "openai"); err != nil || found {
		t.Fatalf("GetCredential on an empty store = found %v, err %v", found, err)
	}
	if err := store.PutCredential(ctx, "providers", "openai", "sk-first"); err != nil {
		t.Fatalf("PutCredential: %v", err)
	}
	value, found, err := store.GetCredential(ctx, "providers", "openai")
	if err != nil || !found || value != "sk-first" {
		t.Fatalf("GetCredential = %q, %v, %v; want sk-first, true, nil", value, found, err)
	}

	// The upsert replaces the value and keeps the creation time; the update
	// time moves forward.
	createdBefore := credentialCreatedMs(t, store, "providers", "openai")
	time.Sleep(2 * time.Millisecond)
	if err := store.PutCredential(ctx, "providers", "openai", "sk-second"); err != nil {
		t.Fatalf("PutCredential (replace): %v", err)
	}
	if value, _, _ := store.GetCredential(ctx, "providers", "openai"); value != "sk-second" {
		t.Fatalf("replaced value = %q, want sk-second", value)
	}
	if createdAfter := credentialCreatedMs(t, store, "providers", "openai"); createdAfter != createdBefore {
		t.Errorf("created_ms changed on upsert: %d -> %d", createdBefore, createdAfter)
	}
	createdMs, updatedMs := credentialTimes(t, store, "providers", "openai")
	if updatedMs < createdMs {
		t.Errorf("updated_ms %d is before created_ms %d", updatedMs, createdMs)
	}

	// Scopes are separate namespaces.
	if _, found, _ := store.GetCredential(ctx, "mcp", "openai"); found {
		t.Error("an MCP lookup found a provider credential")
	}
	if err := store.PutCredential(ctx, "mcp", "openai", "mcp-value"); err != nil {
		t.Fatalf("PutCredential (mcp): %v", err)
	}
	if value, _, _ := store.GetCredential(ctx, "mcp", "openai"); value != "mcp-value" {
		t.Errorf("mcp value = %q, want mcp-value", value)
	}

	ids, err := store.ListCredentialIDs(ctx, "providers")
	if err != nil {
		t.Fatalf("ListCredentialIDs: %v", err)
	}
	if len(ids) != 1 || ids[0] != "openai" {
		t.Errorf("provider IDs = %v, want [openai]", ids)
	}

	deleted, err := store.DeleteCredential(ctx, "providers", "openai")
	if err != nil || !deleted {
		t.Fatalf("DeleteCredential = %v, %v; want true, nil", deleted, err)
	}
	if _, found, _ := store.GetCredential(ctx, "providers", "openai"); found {
		t.Error("the deleted credential is still readable")
	}
	if deleted, err := store.DeleteCredential(ctx, "providers", "openai"); err != nil || deleted {
		t.Errorf("second DeleteCredential = %v, %v; want false, nil", deleted, err)
	}
}

// TestCredentialScopeIsConstrained protects the schema: the credential table
// accepts the two API scopes and nothing else.
func TestCredentialScopeIsConstrained(t *testing.T) {
	t.Parallel()

	store := openCredentialsTestStore(t)
	err := store.PutCredential(context.Background(), "sessions", "openai", "value")
	if err == nil {
		t.Fatal("PutCredential with an unknown scope succeeded")
	}
}

// TestCredentialsSurviveAReopen protects the restart path: the value comes
// back from the database, not from a process-local index.
func TestCredentialsSurviveAReopen(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := store.PutCredential(ctx, "providers", "anthropic", "sk-restart"); err != nil {
		t.Fatalf("PutCredential: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	value, found, err := reopened.GetCredential(ctx, "providers", "anthropic")
	if err != nil || !found || value != "sk-restart" {
		t.Fatalf("GetCredential after reopen = %q, %v, %v", value, found, err)
	}
}

// credentialTimes reads a row's timestamps straight from the database, so a
// behavior that only holds in Go memory cannot pass the test.
func credentialTimes(t *testing.T, store *state.Store, scope, id string) (createdMs, updatedMs int64) {
	t.Helper()
	row := store.Read.QueryRow(`SELECT created_ms, updated_ms FROM credentials WHERE scope = ? AND id = ?`, scope, id)
	if err := row.Scan(&createdMs, &updatedMs); err != nil {
		t.Fatalf("read credential times: %v", err)
	}
	return createdMs, updatedMs
}

func credentialCreatedMs(t *testing.T, store *state.Store, scope, id string) int64 {
	t.Helper()
	createdMs, _ := credentialTimes(t, store, scope, id)
	return createdMs
}

// TestCredentialTableIsStrict ensures the migration follows the repository's
// STRICT-table rule, so a column's declared type is enforced.
func TestCredentialTableIsStrict(t *testing.T) {
	t.Parallel()

	store := openCredentialsTestStore(t)
	var schema string
	row := store.Read.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'credentials'`)
	if err := row.Scan(&schema); err != nil {
		t.Fatalf("read schema: %v", err)
	}
	if !strings.HasSuffix(strings.TrimSpace(schema), "STRICT") {
		t.Errorf("credentials table is not STRICT: %s", schema)
	}
}
