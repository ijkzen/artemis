package state

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"
)

// A database migrated only through 0034 upgrades cleanly to 0035 and gains
// session_move_controls; pre-0035 handles guard reads and applies without
// touching the missing table, and refuse Put with an explicit schema error.
func TestMigrationFrom34CreatesSessionMoveControls(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	entries, err := fs.ReadDir(migrationsFS(), ".")
	if err != nil {
		t.Fatal(err)
	}
	through34 := fstest.MapFS{}
	for _, entry := range entries {
		if entry.Name() >= "0035_" {
			continue
		}
		data, readErr := fs.ReadFile(migrationsFS(), entry.Name())
		if readErr != nil {
			t.Fatal(readErr)
		}
		through34[entry.Name()] = &fstest.MapFile{Data: data}
	}

	dir := t.TempDir()
	oldStore, err := openWithMigrations(ctx, dir, through34)
	if err != nil {
		t.Fatalf("openWithMigrations through 34: %v", err)
	}
	if oldStore.SchemaVersion != 34 {
		t.Fatalf("SchemaVersion before upgrade = %d, want 34", oldStore.SchemaVersion)
	}
	session, err := oldStore.CreateSession(ctx, mustOldWorkspace(t, oldStore), "pre-0035")
	if err != nil {
		t.Fatal(err)
	}
	if oldStore.HasSessionMoveControl(ctx, session.ID) {
		t.Fatal("pre-0035 HasSessionMoveControl returned true")
	}
	if _, err := oldStore.SessionMoveControl(ctx, session.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pre-0035 SessionMoveControl = %v, want ErrNotFound", err)
	}
	if _, applied, applyErr := oldStore.ApplySessionMoveControl(ctx, session.ID, "note"); applyErr != nil || applied {
		t.Fatalf("pre-0035 ApplySessionMoveControl = %v, %v; want false, nil", applyErr, applied)
	}
	if _, err := oldStore.PutSessionMoveControl(ctx, session.ID, t.TempDir(), ""); err == nil {
		t.Fatal("pre-0035 PutSessionMoveControl succeeded without table")
	}
	if err := oldStore.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open upgraded store: %v", err)
	}
	defer func() { _ = upgraded.Close() }()
	if upgraded.SchemaVersion != LatestSchemaVersion || upgraded.SchemaVersion != 35 {
		t.Fatalf("upgraded SchemaVersion = %d, want LatestSchemaVersion 35", upgraded.SchemaVersion)
	}
	list, err := upgraded.ListSessionMoveControls(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("upgraded ListSessionMoveControls = %+v, %v", list, err)
	}
}

func mustOldWorkspace(t *testing.T, store *Store) string {
	t.Helper()
	ws, err := store.RegisterWorkspace(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return ws.ID
}
