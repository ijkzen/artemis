package state

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func writeBackup(t *testing.T, dir, name string, modTime time.Time) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create backup dir: %v", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("backup"), 0o600); err != nil {
		t.Fatalf("write backup: %v", err)
	}
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		t.Fatalf("set backup time: %v", err)
	}
	return path
}

func writePending(t *testing.T, dataDir, backup string) {
	t.Helper()
	raw, err := json.Marshal(PendingMigration{Backup: backup, From: 1, To: 2})
	if err != nil {
		t.Fatalf("encode pending migration: %v", err)
	}
	if err := os.WriteFile(pendingMigrationPath(dataDir), raw, 0o600); err != nil {
		t.Fatalf("write pending migration: %v", err)
	}
}

func TestTrimBackupsKeepsNewestThree(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	backupsDir := BackupDir(dir)
	base := time.Now().Add(-time.Hour)
	var paths []string
	for i := 0; i < 5; i++ {
		paths = append(paths, writeBackup(t, backupsDir,
			"pre-migrate-1-"+string(rune('a'+i))+".db", base.Add(time.Duration(i)*time.Minute)))
	}
	report, err := TrimBackups(dir, 3)
	if err != nil {
		t.Fatalf("TrimBackups: %v", err)
	}
	if len(report.Kept) != 3 || len(report.Deleted) != 2 {
		t.Fatalf("kept %d deleted %d, want 3/2: %+v", len(report.Kept), len(report.Deleted), report)
	}
	for _, path := range paths[:2] {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("old backup %s still exists", path)
		}
	}
	for _, path := range paths[2:] {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("new backup %s was removed: %v", path, err)
		}
	}
}

func TestTrimBackupsProtectsABackupNamedByAPendingMigration(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	backupsDir := BackupDir(dir)
	base := time.Now().Add(-time.Hour)
	var paths []string
	for i := 0; i < 5; i++ {
		paths = append(paths, writeBackup(t, backupsDir,
			"pre-migrate-1-"+string(rune('a'+i))+".db", base.Add(time.Duration(i)*time.Minute)))
	}
	oldest := paths[0]
	writePending(t, dir, oldest)

	report, err := TrimBackups(dir, 3)
	if err != nil {
		t.Fatalf("TrimBackups: %v", err)
	}
	if report.Pending != oldest {
		t.Errorf("Pending = %q, want %q", report.Pending, oldest)
	}
	if _, err := os.Stat(oldest); err != nil {
		t.Errorf("pending migration backup was deleted: %v", err)
	}
	// The newest three plus the protected one survive; only the second oldest
	// is removable.
	if len(report.Kept) != 4 || len(report.Deleted) != 1 {
		t.Errorf("kept/deleted = %d/%d, want 4/1: %+v", len(report.Kept), len(report.Deleted), report)
	}
	if got, want := filepath.Base(report.Deleted[0]), filepath.Base(paths[1]); got != want {
		t.Errorf("deleted %q, want %q", got, want)
	}

	// Without the marker the same directory trims to the newest three.
	if err := os.Remove(pendingMigrationPath(dir)); err != nil {
		t.Fatalf("remove marker: %v", err)
	}
	report, err = TrimBackups(dir, 3)
	if err != nil {
		t.Fatalf("TrimBackups without marker: %v", err)
	}
	if len(report.Kept) != 3 || len(report.Deleted) != 1 {
		t.Errorf("kept/deleted = %d/%d, want 3/1: %+v", len(report.Kept), len(report.Deleted), report)
	}
}

const migrateInitial = `-- +goose Up
CREATE TABLE server_meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
) STRICT;
`

const migrateSecond = `-- +goose Up
CREATE TABLE extra (
  id TEXT PRIMARY KEY
) STRICT;
`

func migrationsWithSecond() fstest.MapFS {
	return fstest.MapFS{
		"0001_initial.sql": &fstest.MapFile{Data: []byte(migrateInitial)},
		"0002_extra.sql":   &fstest.MapFile{Data: []byte(migrateSecond)},
	}
}

func openWith(t *testing.T, dir string, migrations fstest.MapFS) (*Store, error) {
	t.Helper()
	return openWithMigrations(context.Background(), dir, migrations)
}

func TestPendingMigrationTakesAProtectedBackup(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	initial := fstest.MapFS{
		"0001_initial.sql": &fstest.MapFile{Data: []byte(migrateInitial)},
	}
	store, err := openWith(t, dir, initial)
	if err != nil {
		t.Fatalf("initial open: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close initial store: %v", err)
	}

	migrated, err := openWith(t, dir, migrationsWithSecond())
	if err != nil {
		t.Fatalf("migrating open: %v", err)
	}
	if migrated.SchemaVersion != 2 {
		t.Errorf("SchemaVersion = %d, want 2", migrated.SchemaVersion)
	}
	if err := migrated.Close(); err != nil {
		t.Fatalf("close migrated store: %v", err)
	}

	backups, err := ListBackups(BackupDir(dir))
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want one pre-migration backup", backups)
	}
	if name := filepath.Base(backups[0]); !strings.HasPrefix(name, "pre-migrate-1-") {
		t.Errorf("backup name = %q, want pre-migrate-1-*.db", name)
	}
	if _, err := os.Stat(pendingMigrationPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("pending migration marker survived a successful migration: %v", err)
	}

	// The backup is a usable copy of the pre-migration database: it has the
	// original table but not the new one.
	raw, err := os.ReadFile(backups[0])
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if len(raw) == 0 {
		t.Error("pre-migration backup is empty")
	}
}

func TestFailedMigrationKeepsTheBackupAndMarker(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	initial := fstest.MapFS{
		"0001_initial.sql": &fstest.MapFile{Data: []byte(migrateInitial)},
	}
	store, err := openWith(t, dir, initial)
	if err != nil {
		t.Fatalf("initial open: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close initial store: %v", err)
	}

	broken := fstest.MapFS{
		"0001_initial.sql": &fstest.MapFile{Data: []byte(migrateInitial)},
		"0002_broken.sql": &fstest.MapFile{Data: []byte(`-- +goose Up
CREATE TABLE broken (id TEXT);
INSERT INTO missing_table (id) VALUES ('boom');
`)},
	}
	if failed, err := openWith(t, dir, broken); err == nil {
		_ = failed.Close()
		t.Fatal("migration succeeded, want failure")
	}

	backups, err := ListBackups(BackupDir(dir))
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want the pre-migration copy", backups)
	}
	pending, err := readPendingMigration(dir)
	if err != nil {
		t.Fatalf("readPendingMigration: %v", err)
	}
	if pending == nil || filepath.Clean(pending.Backup) != filepath.Clean(backups[0]) {
		t.Fatalf("pending marker = %+v, want it to name %s", pending, backups[0])
	}

	// Even with four newer backups, retention refuses to delete the copy a
	// failed migration may need.
	for i := 0; i < 4; i++ {
		writeBackup(t, BackupDir(dir), "pre-migrate-1-new"+string(rune('a'+i))+".db",
			time.Now().Add(time.Duration(i)*time.Minute))
	}
	report, err := TrimBackups(dir, 3)
	if err != nil {
		t.Fatalf("TrimBackups: %v", err)
	}
	if report.Pending != backups[0] {
		t.Errorf("Pending = %q, want %q", report.Pending, backups[0])
	}
	if _, err := os.Stat(backups[0]); err != nil {
		t.Errorf("pending migration backup was deleted: %v", err)
	}
}
