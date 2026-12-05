package state

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"
)

const initialMigration = `-- +goose Up
CREATE TABLE server_meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
) STRICT;
`

func TestNewerSchemaRefusesStartup(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx,
		"INSERT INTO goose_db_version (version_id, is_applied) VALUES (999, 1)",
	); err != nil {
		t.Fatalf("record newer schema: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	again, err := Open(ctx, dir)
	if err == nil {
		_ = again.Close()
		t.Fatal("Open succeeded with a newer schema, want SchemaTooNewError")
	}
	var tooNew *SchemaTooNewError
	if !errors.As(err, &tooNew) {
		t.Fatalf("error = %v, want *SchemaTooNewError", err)
	}
	if tooNew.Database != 999 || tooNew.Supported != LatestSchemaVersion {
		t.Errorf("SchemaTooNewError = %+v, want database 999 supported %d", tooNew, LatestSchemaVersion)
	}
}

func TestFailedMigrationLeavesPreviousDatabaseUsable(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx,
		"INSERT INTO server_meta (key, value) VALUES ('probe', 'survives')",
	); err != nil {
		t.Fatalf("insert probe: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// A migration newer than every embedded one fails on its first statement.
	broken := fstest.MapFS{
		"0001_server_meta.sql": &fstest.MapFile{Data: []byte(initialMigration)},
		"9999_broken.sql": &fstest.MapFile{Data: []byte(`-- +goose Up
CREATE TABLE broken (id TEXT);
INSERT INTO missing_table (id) VALUES ('boom');
`)},
	}
	if failed, err := openWithMigrations(ctx, dir, broken); err == nil {
		_ = failed.Close()
		t.Fatal("openWithMigrations succeeded, want migration failure")
	} else if errors.Is(err, ErrLocked) {
		t.Fatalf("migration failure leaked the lock: %v", err)
	}

	recovered, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen after failed migration: %v", err)
	}
	defer func() { _ = recovered.Close() }()

	if recovered.SchemaVersion != LatestSchemaVersion {
		t.Errorf("SchemaVersion = %d, want %d", recovered.SchemaVersion, LatestSchemaVersion)
	}
	var value string
	if err := recovered.Read.QueryRowContext(ctx,
		"SELECT value FROM server_meta WHERE key = 'probe'",
	).Scan(&value); err != nil {
		t.Fatalf("read probe after failed migration: %v", err)
	}
	if value != "survives" {
		t.Errorf("probe = %q, want survives", value)
	}
	var brokenTables int
	if err := recovered.Read.QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'broken'",
	).Scan(&brokenTables); err != nil {
		t.Fatalf("read broken table: %v", err)
	}
	if brokenTables != 0 {
		t.Errorf("failed migration left %d broken tables, want 0", brokenTables)
	}
}
