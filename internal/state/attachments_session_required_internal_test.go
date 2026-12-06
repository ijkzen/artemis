package state

import (
	"context"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// withdrawnWorkspaceAttachments is the exact 0020 the repository carried when
// the workspace-attachment experiment shipped. A database may have applied it
// before the experiment was withdrawn, so the restoring migration is tested
// against a schema it actually produced: session_id optional and one
// session-less row present.
const withdrawnWorkspaceAttachments = `-- +goose Up
-- +goose NO TRANSACTION
-- An MCP resource read is workspace-scoped: the read happens without a
-- session, but its larger or binary content is still stored as an attachment
-- behind an attachment ID. session_id becomes optional; a row with NULL
-- names only its workspace, is swept with the other unreferenced uploads,
-- and is never exported, because no session carries it.
--
-- SQLite cannot drop a NOT NULL in place, so the table is rebuilt. Foreign
-- keys are disabled around the rebuild and re-enabled after: attachment_refs
-- keeps naming ` + "`attachments`" + `, which resolves to the rebuilt table by name.
PRAGMA foreign_keys=OFF;
CREATE TABLE attachments_rebuilt (
  id           TEXT PRIMARY KEY,            -- att_
  session_id   TEXT REFERENCES sessions(id) ON DELETE CASCADE,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  filename     TEXT NOT NULL,
  mime         TEXT NOT NULL,
  size         INTEGER NOT NULL,
  sha256       TEXT NOT NULL,               -- lowercase hex digest of the blob
  kind         TEXT NOT NULL
               CHECK (kind IN ('text','image','pdf','directory','binary')),
  width        INTEGER NOT NULL DEFAULT 0,  -- images only
  height       INTEGER NOT NULL DEFAULT 0,  -- images only
  created_ms   INTEGER NOT NULL
) STRICT;
INSERT INTO attachments_rebuilt
  SELECT id, session_id, workspace_id, filename, mime, size, sha256, kind,
         width, height, created_ms
  FROM attachments;
DROP TABLE attachments;
ALTER TABLE attachments_rebuilt RENAME TO attachments;
CREATE INDEX attachments_by_session ON attachments(session_id, created_ms, id);
CREATE INDEX attachments_by_hash ON attachments(sha256);
PRAGMA foreign_keys=ON;
`

// migrationSet returns an fs.FS carrying the embedded migrations up to
// version upTo, so a test can open a database at an older schema version
// before migrating it in place. withdrawn fills a version the embedded set no
// longer carries, such as a database that applied the withdrawn 0020.
func migrationSet(t *testing.T, upTo int64, withdrawn map[int64]string) fs.FS {
	t.Helper()
	full := migrationsFS()
	entries, err := fs.ReadDir(full, ".")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	out := fstest.MapFS{}
	for _, entry := range entries {
		version, err := strconv.ParseInt(strings.SplitN(entry.Name(), "_", 2)[0], 10, 64)
		if err != nil {
			t.Fatalf("parse migration name %s: %v", entry.Name(), err)
		}
		if version > upTo {
			continue
		}
		data, err := fs.ReadFile(full, entry.Name())
		if err != nil {
			t.Fatalf("read migration %s: %v", entry.Name(), err)
		}
		out[entry.Name()] = &fstest.MapFile{Data: data}
	}
	for version, content := range withdrawn {
		if version > upTo {
			continue
		}
		out[strconv.FormatInt(version, 10)+"_withdrawn.sql"] = &fstest.MapFile{Data: []byte(content)}
	}
	return out
}

// TestMigrationRestoresSessionAttachmentsInPlace takes a database that applied
// the withdrawn workspace-attachment rebuild — session_id optional, one
// session-less row present — through 0021: the session-less row is dropped,
// the session's rows and bytes survive, and session_id is required again.
func TestMigrationRestoresSessionAttachmentsInPlace(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	old, err := openWithMigrations(ctx, dir, migrationSet(t, 20,
		map[int64]string{20: withdrawnWorkspaceAttachments}))
	if err != nil {
		t.Fatalf("open at v20: %v", err)
	}
	workspace, err := old.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := old.CreateSession(ctx, workspace.ID, "before")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	kept, err := old.CreateAttachment(ctx, NewAttachment{
		SessionID: session.ID,
		Filename:  "kept.txt",
		Reader:    strings.NewReader("kept bytes"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	// The session-less row 0020's schema allowed, as the withdrawn path wrote
	// it: no session, the workspace only.
	const schemaless = `
		INSERT INTO attachments (id, session_id, workspace_id, filename, mime, size, sha256,
		                         kind, width, height, created_ms)
		VALUES (?, NULL, ?, 'mcp-docs-payload.bin', 'application/octet-stream', 5,
		        '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', 'binary', 0, 0, ?)`
	if err := old.write(ctx, func(ctx context.Context, w *writeTx) error {
		_, err := w.tx.ExecContext(ctx, schemaless, "att_9999", workspace.ID, nowMs())
		return err
	}); err != nil {
		t.Fatalf("insert the session-less row: %v", err)
	}
	if err := old.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	migrated, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen with the restoring migration: %v", err)
	}
	t.Cleanup(func() { _ = migrated.Close() })
	if migrated.SchemaVersion != LatestSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", migrated.SchemaVersion, LatestSchemaVersion)
	}

	list, err := migrated.ListAttachments(ctx, session.ID)
	if err != nil || len(list) != 1 || list[0].ID != kept.ID {
		t.Fatalf("attachments after migration = %+v, %v, want %s", list, err, kept.ID)
	}
	file, _, err := migrated.OpenAttachment(ctx, kept.ID)
	if err != nil {
		t.Fatalf("OpenAttachment: %v", err)
	}
	body, err := io.ReadAll(file)
	_ = file.Close()
	if err != nil || string(body) != "kept bytes" {
		t.Fatalf("attachment body = %q, %v", body, err)
	}

	// session_id is required again: a row without a session is refused, and
	// the session-less row the old schema held is gone.
	if err := migrated.write(ctx, func(ctx context.Context, w *writeTx) error {
		_, err := w.tx.ExecContext(ctx, schemaless, "att_9998", workspace.ID, nowMs())
		if err == nil {
			t.Error("a session-less attachment row was accepted after the migration")
		}
		return nil
	}); err != nil {
		t.Fatalf("probe the restored constraint: %v", err)
	}
}
