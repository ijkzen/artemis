package state

import (
	"context"
	"io/fs"
	"testing"
	"testing/fstest"
)

// A database migrated only through 0032 upgrades cleanly to 0033 and gains an
// empty execution-claim table without disturbing existing sessions.
func TestMigrationFrom32CreatesExecutionClaims(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	entries, err := fs.ReadDir(migrationsFS(), ".")
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	through32 := fstest.MapFS{}
	for _, entry := range entries {
		if entry.Name() >= "0033_" {
			continue
		}
		data, err := fs.ReadFile(migrationsFS(), entry.Name())
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		through32[entry.Name()] = &fstest.MapFile{Data: data}
	}

	dir := t.TempDir()
	oldStore, err := openWithMigrations(ctx, dir, through32)
	if err != nil {
		t.Fatalf("openWithMigrations through 32: %v", err)
	}
	if oldStore.SchemaVersion != 32 {
		t.Fatalf("SchemaVersion before upgrade = %d, want 32", oldStore.SchemaVersion)
	}
	workspace, err := oldStore.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := oldStore.CreateSession(ctx, workspace.ID, "pre-upgrade")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := oldStore.Close(); err != nil {
		t.Fatalf("Close old store: %v", err)
	}

	// At version 32 there is no claim table to read.
	migrated, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open upgraded store: %v", err)
	}
	t.Cleanup(func() { _ = migrated.Close() })
	if migrated.SchemaVersion != LatestSchemaVersion || migrated.SchemaVersion < 33 {
		t.Fatalf("migrated SchemaVersion = %d, want LatestSchemaVersion >= 33", migrated.SchemaVersion)
	}
	claims, err := migrated.SuspendedRootClaims(ctx)
	if err != nil || len(claims) != 0 {
		t.Fatalf("claims after upgrade = %+v, %v; want empty", claims, err)
	}
	got, err := migrated.GetSession(ctx, session.ID)
	if err != nil || got.Title != "pre-upgrade" {
		t.Fatalf("pre-upgrade session after migration = %+v, %v", got, err)
	}
	if _, err := migrated.AppendClaimedBatch(ctx, session.ID, EventInput{
		Type: "session.renamed", Version: 1, Data: []byte(`{"title":"claimed"}`),
	}); err != nil {
		t.Fatalf("AppendClaimedBatch after migration: %v", err)
	}
	if _, err := migrated.ExecutionClaim(ctx, session.ID); err != nil {
		t.Fatalf("ExecutionClaim after migration: %v", err)
	}
}
