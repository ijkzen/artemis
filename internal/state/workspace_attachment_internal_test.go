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

// migrationSet returns an fs.FS carrying the embedded migrations up to
// version upTo, so a test can open a database at an older schema version
// before migrating it in place.
func migrationSet(t *testing.T, upTo int64) fs.FS {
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
	return out
}

// TestMigrationToWorkspaceAttachmentsRebuildsInPlace migrates a database that
// already carries session attachments to the workspace-attachment schema: the
// rebuilt table keeps the rows readable, the foreign keys stay enforced, and
// a workspace attachment can be stored.
func TestMigrationToWorkspaceAttachmentsRebuildsInPlace(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	old, err := openWithMigrations(ctx, dir, migrationSet(t, 19))
	if err != nil {
		t.Fatalf("open at v19: %v", err)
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
	if err := old.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	migrated, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen with the rebuild migration: %v", err)
	}
	t.Cleanup(func() { _ = migrated.Close() })
	if migrated.SchemaVersion != 20 {
		t.Fatalf("SchemaVersion = %d, want 20", migrated.SchemaVersion)
	}

	// The session's row survived the rebuild with its bytes.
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

	// The foreign keys stayed enforced across the rebuild: a workspace
	// attachment for an unknown workspace is refused.
	if _, err := migrated.CreateWorkspaceAttachment(ctx, "ws_missing",
		"mcp-docs.bin", strings.NewReader("x"), 0); err == nil {
		t.Error("CreateWorkspaceAttachment accepted an unknown workspace")
	}
	stored, err := migrated.CreateWorkspaceAttachment(ctx, workspace.ID,
		"mcp-docs.bin", strings.NewReader("fresh bytes"), 0)
	if err != nil {
		t.Fatalf("CreateWorkspaceAttachment after migration: %v", err)
	}
	if stored.SessionID != "" {
		t.Errorf("sessionId = %q, want empty", stored.SessionID)
	}
}
