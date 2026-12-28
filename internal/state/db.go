package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // register the pure-Go SQLite driver
)

// Store is an open state directory. The writer pool has a single connection so
// every write is serialized; readers use a read-only pool and rely on WAL for
// concurrency.
type Store struct {
	// Dir is the absolute state directory.
	Dir string
	// DB is the read-write pool. All writes go through it.
	DB *sql.DB
	// Read is the read-only pool.
	Read *sql.DB
	// Blobs is the content-addressed blob store under Dir.
	Blobs *BlobStore
	// SchemaVersion is the migration version applied at open.
	SchemaVersion int64

	broker  *broker
	lock    *Lock
	writeMu sync.Mutex
	// blobMu holds retention off an upload, download, or export that is
	// using blob bytes. A sweep takes the write side.
	blobMu    sync.RWMutex
	closeOnce sync.Once
	closeErr  error
}

// OpenOptions customizes Store construction for instrumentation and benchmarks.
type OpenOptions struct {
	// OpenDB, when non-nil, opens the *sql.DB pool for a DSN that already
	// includes all state pragmas (cache_size, foreign_keys, mode=ro, etc.).
	// Callers may wrap connections via modernc.org/sqlite.NewConnector to
	// interpose SQL metrics or benchmark latency/fault injection. Nil uses
	// sql.Open("sqlite", dsn) and is byte-for-byte the historical behavior.
	OpenDB func(dsn string) (*sql.DB, error)
}

// Open locks dir, opens the database, applies pending migrations, and opens the
// blob store. A second call for the same directory returns ErrLocked. A
// database newer than the binary's migrations returns *SchemaTooNewError.
func Open(ctx context.Context, dir string) (*Store, error) {
	return OpenWithOptions(ctx, dir, OpenOptions{})
}

// OpenWithOptions is Open with an optional OpenDB interposition hook.
func OpenWithOptions(ctx context.Context, dir string, opts OpenOptions) (*Store, error) {
	return openWithMigrationsDB(ctx, dir, migrationsFS(), opts.OpenDB)
}

func openWithMigrations(ctx context.Context, dir string, migrations fs.FS) (*Store, error) {
	return openWithMigrationsDB(ctx, dir, migrations, nil)
}

func openWithMigrationsDB(ctx context.Context, dir string, migrations fs.FS, openDB func(string) (*sql.DB, error)) (_ *Store, retErr error) {
	abs, err := EnsureDir(dir)
	if err != nil {
		return nil, err
	}
	lock, err := AcquireLock(abs)
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, lock.Close())
		}
	}()

	db, err := openWriterDB(ctx, filepath.Join(abs, "artemisd.db"), openDB)
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, db.Close())
		}
	}()

	if err := quickCheck(ctx, db); err != nil {
		newest := NewestBackup(abs)
		if newest != "" {
			return nil, fmt.Errorf("state: database integrity check failed: %w; newest backup: %s", err, newest)
		}
		return nil, fmt.Errorf("state: database integrity check failed: %w", err)
	}
	version, err := migrate(ctx, db, migrations, abs)
	if err != nil {
		return nil, err
	}
	if err := secureDatabaseFiles(filepath.Join(abs, "artemisd.db")); err != nil {
		return nil, err
	}

	read, err := openReaderDB(ctx, filepath.Join(abs, "artemisd.db"), openDB)
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, read.Close())
		}
	}()
	if err := secureDatabaseFiles(filepath.Join(abs, "artemisd.db")); err != nil {
		return nil, err
	}

	blobs, err := NewBlobStore(abs)
	if err != nil {
		return nil, err
	}

	return &Store{
		Dir:           abs,
		DB:            db,
		Read:          read,
		Blobs:         blobs,
		SchemaVersion: version,
		broker:        newBroker(),
		lock:          lock,
	}, nil
}

// Close flushes the database, closes both pools, and releases the lock. It is
// idempotent.
func (s *Store) Close() error {
	return s.CloseContext(context.Background())
}

// CloseContext is Close bounded by ctx for the flush pragmas. Callers with a
// shutdown deadline should use it so a busy checkpoint cannot exceed their
// budget.
func (s *Store) CloseContext(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		var errs []error
		if s.Read != nil {
			errs = append(errs, s.Read.Close())
		}
		if s.DB != nil {
			// Refresh planner statistics, then fold the WAL back into the
			// main database before the last connection closes.
			if _, err := s.DB.ExecContext(ctx, "PRAGMA optimize"); err != nil {
				errs = append(errs, fmt.Errorf("state: optimize database: %w", err))
			}
			if _, err := s.DB.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
				errs = append(errs, fmt.Errorf("state: checkpoint database: %w", err))
			}
			errs = append(errs, s.DB.Close())
		}
		if s.lock != nil {
			errs = append(errs, s.lock.Close())
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}

// quickCheck runs SQLite's fast integrity check. A failure refuses startup
// rather than letting the server write to a damaged database.
func quickCheck(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA quick_check")
	if err != nil {
		return fmt.Errorf("state: run quick_check: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var results []string
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			return fmt.Errorf("state: read quick_check: %w", err)
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("state: read quick_check: %w", err)
	}
	if len(results) == 1 && results[0] == "ok" {
		return nil
	}
	if len(results) == 0 {
		return errors.New("state: quick_check returned no result")
	}
	return fmt.Errorf("state: quick_check reported %s", strings.Join(results, "; "))
}

func openWriter(ctx context.Context, path string) (*sql.DB, error) {
	return openWriterDB(ctx, path, nil)
}

func openWriterDB(ctx context.Context, path string, openDB func(string) (*sql.DB, error)) (*sql.DB, error) {
	pragmas := []string{
		"busy_timeout(5000)",
		"foreign_keys(1)",
		"journal_mode(WAL)",
		"synchronous(NORMAL)",
		"temp_store(MEMORY)",
		"cache_size(-8192)", // 8 MiB page cache per writer connection (macOS file cache backs the rest)
		"mmap_size(0)",
		"wal_autocheckpoint(1000)",
		"journal_size_limit(67108864)",
		"auto_vacuum(INCREMENTAL)",
	}
	dsnStr := dsn(path, pragmas, url.Values{"_txlock": {"immediate"}})
	db, err := openPool(dsnStr, openDB)
	if err != nil {
		return nil, fmt.Errorf("state: open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("state: open database: %w", err)
	}
	if err := secureDatabaseFiles(path); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// secureDatabaseFiles tightens the database and its WAL sidecars. The driver
// creates them with the process umask, which may be broader than 0600.
func secureDatabaseFiles(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		name := path + suffix
		if _, err := os.Stat(name); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("state: stat database file: %w", err)
		}
		if err := SecureFile(name); err != nil {
			return err
		}
	}
	return nil
}

func openReader(ctx context.Context, path string) (*sql.DB, error) {
	return openReaderDB(ctx, path, nil)
}

func openReaderDB(ctx context.Context, path string, openDB func(string) (*sql.DB, error)) (*sql.DB, error) {
	pragmas := []string{
		"busy_timeout(5000)",
		"foreign_keys(1)",
		"query_only(1)",
		"temp_store(MEMORY)",
		"cache_size(-8192)", // 8 MiB page cache ceiling per reader connection
		"mmap_size(0)",
	}
	dsnStr := dsn(path, pragmas, url.Values{"mode": {"ro"}})
	db, err := openPool(dsnStr, openDB)
	if err != nil {
		return nil, fmt.Errorf("state: open read-only database: %w", err)
	}
	// Keep 4-way read concurrency, but keep only one idle connection warm.
	// database/sql closes excess returned connections immediately, releasing
	// each closed connection's SQLite page cache to the Go heap. Connections
	// idle for 5 minutes are recycled so idle servers do not pin cached pages.
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetConnMaxLifetime(0)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("state: open read-only database: %w", err)
	}
	return db, nil
}

func openPool(dsnStr string, openDB func(string) (*sql.DB, error)) (*sql.DB, error) {
	if openDB != nil {
		return openDB(dsnStr)
	}
	return sql.Open("sqlite", dsnStr)
}

func dsn(path string, pragmas []string, extra url.Values) string {
	q := url.Values{}
	for _, pragma := range pragmas {
		q.Add("_pragma", pragma)
	}
	for key, values := range extra {
		for _, value := range values {
			q.Add(key, value)
		}
	}
	uPath := filepath.ToSlash(path)
	if !strings.HasPrefix(uPath, "/") {
		// Windows volumes: file:///C:/...
		uPath = "/" + uPath
	}
	u := url.URL{Scheme: "file", Path: uPath, RawQuery: q.Encode()}
	return u.String()
}
