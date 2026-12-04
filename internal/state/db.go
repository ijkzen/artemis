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

	broker    *broker
	lock      *Lock
	writeMu   sync.Mutex
	closeOnce sync.Once
	closeErr  error
}

// Open locks dir, opens the database, applies pending migrations, and opens the
// blob store. A second call for the same directory returns ErrLocked. A
// database newer than the binary's migrations returns *SchemaTooNewError.
func Open(ctx context.Context, dir string) (*Store, error) {
	return openWithMigrations(ctx, dir, migrationsFS())
}

func openWithMigrations(ctx context.Context, dir string, migrations fs.FS) (_ *Store, retErr error) {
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

	db, err := openWriter(ctx, filepath.Join(abs, "artemisd.db"))
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, db.Close())
		}
	}()

	version, err := migrate(ctx, db, migrations)
	if err != nil {
		return nil, err
	}
	if err := secureDatabaseFiles(filepath.Join(abs, "artemisd.db")); err != nil {
		return nil, err
	}

	read, err := openReader(ctx, filepath.Join(abs, "artemisd.db"))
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

func openWriter(ctx context.Context, path string) (*sql.DB, error) {
	pragmas := []string{
		"busy_timeout(5000)",
		"foreign_keys(1)",
		"journal_mode(WAL)",
		"synchronous(NORMAL)",
		"temp_store(MEMORY)",
		"cache_size(-32768)",
		"mmap_size(0)",
		"wal_autocheckpoint(1000)",
		"journal_size_limit(67108864)",
		"auto_vacuum(INCREMENTAL)",
	}
	db, err := sql.Open("sqlite", dsn(path, pragmas, url.Values{"_txlock": {"immediate"}}))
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
	pragmas := []string{
		"busy_timeout(5000)",
		"foreign_keys(1)",
		"query_only(1)",
		"temp_store(MEMORY)",
		"cache_size(-32768)",
		"mmap_size(0)",
	}
	db, err := sql.Open("sqlite", dsn(path, pragmas, url.Values{"mode": {"ro"}}))
	if err != nil {
		return nil, fmt.Errorf("state: open read-only database: %w", err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(0)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("state: open read-only database: %w", err)
	}
	return db, nil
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
