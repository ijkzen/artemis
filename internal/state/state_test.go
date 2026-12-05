package state_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
)

func TestDefaultDirHonoursEnvironment(t *testing.T) {
	want := filepath.Join(t.TempDir(), "explicit")
	t.Setenv("ARTEMIS_DATA_DIR", want)

	got, err := state.DefaultDir()
	if err != nil {
		t.Fatalf("DefaultDir: %v", err)
	}
	if got != want {
		t.Errorf("DefaultDir = %q, want %q", got, want)
	}
}

func TestEnsureDirCreatesPrivateDirectory(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "nested", "state")
	abs, err := state.EnsureDir(dir)
	if err != nil {
		t.Fatalf("EnsureDir: %v", err)
	}
	if abs != dir {
		t.Errorf("EnsureDir = %q, want %q", abs, dir)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Errorf("directory mode = %o, want 700", perm)
		}
	}
}

func TestEnsureDirTightensBroadPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not model Unix permission bits")
	}
	t.Parallel()

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if _, err := state.EnsureDir(dir); err != nil {
		t.Fatalf("EnsureDir: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Errorf("directory mode = %o, want 700", perm)
	}
}

func TestOpenCreatesWALDatabase(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if got, want := store.SchemaVersion, state.LatestSchemaVersion; got != want {
		t.Errorf("SchemaVersion = %d, want %d", got, want)
	}

	var journalMode string
	if err := store.DB.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Errorf("journal_mode = %q, want wal", journalMode)
	}

	var foreignKeys int
	if err := store.DB.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatalf("read foreign_keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Errorf("foreign_keys = %d, want 1", foreignKeys)
	}

	var tables int
	if err := store.Read.QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'server_meta'",
	).Scan(&tables); err != nil {
		t.Fatalf("read schema: %v", err)
	}
	if tables != 1 {
		t.Errorf("server_meta tables = %d, want 1", tables)
	}

	if runtime.GOOS != "windows" {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			path := filepath.Join(store.Dir, "artemisd.db"+suffix)
			info, err := os.Stat(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				t.Fatalf("stat %s: %v", filepath.Base(path), err)
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Errorf("%s mode = %o, want 600", filepath.Base(path), perm)
			}
		}
	}
}

func TestOpenRefusesASecondInstance(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	first, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	defer func() { _ = first.Close() }()

	second, err := state.Open(ctx, dir)
	if err == nil {
		_ = second.Close()
		t.Fatal("second Open succeeded, want ErrLocked")
	}
	if !errors.Is(err, state.ErrLocked) {
		t.Errorf("second Open error = %v, want ErrLocked", err)
	}
}

func TestCloseReleasesLockAndPersistsData(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	first, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	if _, err := first.DB.ExecContext(ctx,
		"INSERT INTO server_meta (key, value) VALUES ('server_id', 'srv_test')",
	); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	second, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = second.Close() }()

	var value string
	if err := second.Read.QueryRowContext(ctx,
		"SELECT value FROM server_meta WHERE key = 'server_id'",
	).Scan(&value); err != nil {
		t.Fatalf("read persisted row: %v", err)
	}
	if value != "srv_test" {
		t.Errorf("server_id = %q, want srv_test", value)
	}
}

func TestBlobStoreIsContentAddressed(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	hash, size, err := store.Blobs.Put(ctx, strings.NewReader("hello blob"))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if size != int64(len("hello blob")) {
		t.Errorf("size = %d, want %d", size, len("hello blob"))
	}
	const wantHash = "e997afd18e5f6be004fc193aed2c90291e68ab2c7599a62538c935b7fca6ab0f"
	if got := hash.String(); got != wantHash {
		t.Errorf("hash = %s, want %s", got, wantHash)
	}
	if !strings.HasSuffix(store.Blobs.Path(hash), filepath.Join("sha256", "e9", "97", wantHash)) {
		t.Errorf("path = %s, want the sha256/e9/97 layout", store.Blobs.Path(hash))
	}

	again, _, err := store.Blobs.Put(ctx, strings.NewReader("hello blob"))
	if err != nil {
		t.Fatalf("second Put: %v", err)
	}
	if again != hash {
		t.Errorf("second hash = %s, want %s", again, hash)
	}

	reader, err := store.Blobs.Open(hash)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read blob: %v", err)
	}
	if string(data) != "hello blob" {
		t.Errorf("blob = %q, want hello blob", data)
	}
	if !store.Blobs.Has(hash) {
		t.Error("Has = false, want true")
	}
	if _, err := store.Blobs.Open(state.Hash{}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Open(missing) error = %v, want os.ErrNotExist", err)
	}
}
