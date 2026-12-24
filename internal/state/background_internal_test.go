package state

import (
	"context"
	"io/fs"
	"testing"
	"testing/fstest"
)

// A database migrated only through 0033 upgrades cleanly to 0034 and gains an
// empty background_notifications table; pre-0034 store handles guard reads
// and writes without touching the missing table.
func TestMigrationFrom33CreatesBackgroundNotifications(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	entries, err := fs.ReadDir(migrationsFS(), ".")
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	through33 := fstest.MapFS{}
	for _, entry := range entries {
		if entry.Name() >= "0034_" {
			continue
		}
		data, err := fs.ReadFile(migrationsFS(), entry.Name())
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		through33[entry.Name()] = &fstest.MapFile{Data: data}
	}

	dir := t.TempDir()
	oldStore, err := openWithMigrations(ctx, dir, through33)
	if err != nil {
		t.Fatalf("openWithMigrations through 33: %v", err)
	}
	if oldStore.SchemaVersion != 33 {
		t.Fatalf("SchemaVersion before upgrade = %d, want 33", oldStore.SchemaVersion)
	}
	workspace, err := oldStore.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := oldStore.CreateSession(ctx, workspace.ID, "pre-upgrade")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	// Pre-0034 handles do not error on the absent table.
	if err := oldStore.PutBackgroundNotification(ctx, BackgroundNotification{
		NotificationID: "msg_pre", JobID: "job_pre", Kind: BackgroundKindShell,
		SessionID: session.ID, Command: "echo hi", Status: BackgroundStatusRunning,
	}); err != nil {
		t.Fatalf("Put on pre-0034 handle: %v", err)
	}
	if list, err := oldStore.ListBackgroundNotifications(ctx); err != nil || len(list) != 0 {
		t.Fatalf("List on pre-0034 handle = %v, %v; want empty", list, err)
	}
	if err := oldStore.Close(); err != nil {
		t.Fatalf("Close old store: %v", err)
	}

	migrated, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open upgraded store: %v", err)
	}
	defer func() { _ = migrated.Close() }()
	if migrated.SchemaVersion != LatestSchemaVersion || migrated.SchemaVersion < 34 {
		t.Fatalf("migrated SchemaVersion = %d, want LatestSchemaVersion >= 34", migrated.SchemaVersion)
	}
	if list, err := migrated.ListBackgroundNotifications(ctx); err != nil || len(list) != 0 {
		t.Fatalf("migrated List = %v, %v; want empty", list, err)
	}
	rec := BackgroundNotification{
		NotificationID: "msg_after", JobID: "job_after", Kind: BackgroundKindShell,
		SessionID: session.ID, Command: "echo hi", Status: BackgroundStatusRunning,
	}
	if err := migrated.PutBackgroundNotification(ctx, rec); err != nil {
		t.Fatalf("Put after migration: %v", err)
	}
	if got, err := migrated.BackgroundNotification(ctx, "msg_after"); err != nil || got.Command != "echo hi" {
		t.Fatalf("BackgroundNotification after migration = %+v, %v", got, err)
	}
}
