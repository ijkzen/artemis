package state

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var embeddedMigrations embed.FS

// LatestSchemaVersion is the newest embedded migration. A fully migrated
// database reports this version.
var LatestSchemaVersion = latestMigrationVersion()

func latestMigrationVersion() int64 {
	entries, err := fs.ReadDir(migrationsFS(), ".")
	if err != nil {
		panic(fmt.Sprintf("state: read embedded migrations: %v", err))
	}
	var latest int64
	for _, entry := range entries {
		prefix, _, ok := strings.Cut(entry.Name(), "_")
		if !ok {
			continue
		}
		version, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			continue
		}
		if version > latest {
			latest = version
		}
	}
	return latest
}

// SchemaTooNewError reports that the database was migrated by a newer binary.
// Startup refuses rather than risk writing a schema it does not understand.
type SchemaTooNewError struct {
	Database  int64
	Supported int64
}

func (e *SchemaTooNewError) Error() string {
	return fmt.Sprintf(
		"state: database schema version %d is newer than supported version %d; upgrade artemisd",
		e.Database, e.Supported,
	)
}

func migrationsFS() fs.FS {
	sub, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		// The embed pattern and directory are fixed at build time.
		panic(fmt.Sprintf("state: embedded migrations: %v", err))
	}
	return sub
}

// migrate applies pending forward-only migrations. A database whose recorded
// version is above the newest embedded migration is refused before any write.
// When dataDir is non-empty and migrations are pending, the database is copied
// to a pre-migration backup first and a marker protects that backup until the
// migration commits. The shadow projection passes an empty dataDir.
func migrate(ctx context.Context, db *sql.DB, fsys fs.FS, dataDir string) (int64, error) {
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, fsys)
	if err != nil {
		return 0, fmt.Errorf("state: load migrations: %w", err)
	}

	var maxSupported int64
	for _, source := range provider.ListSources() {
		if source.Version > maxSupported {
			maxSupported = source.Version
		}
	}
	if maxSupported == 0 {
		return 0, fmt.Errorf("state: no embedded migrations")
	}

	current, err := provider.GetDBVersion(ctx)
	if err != nil {
		return 0, fmt.Errorf("state: read database schema version: %w", err)
	}
	if current > maxSupported {
		return 0, &SchemaTooNewError{Database: current, Supported: maxSupported}
	}

	backup := ""
	if dataDir != "" && current > 0 && current < maxSupported {
		var err error
		backup, err = backupBeforeMigration(ctx, db, dataDir, current, maxSupported)
		if err != nil {
			// Pending migrations are mandatory to back up: a failed schema
			// change must always be recoverable from a known copy.
			return 0, err
		}
	}

	if _, err := provider.Up(ctx); err != nil {
		if backup != "" {
			return 0, fmt.Errorf("state: migrate database: %w (restore the pre-migration backup: %s)", err, backup)
		}
		return 0, fmt.Errorf("state: migrate database: %w", err)
	}
	if dataDir != "" {
		// The migration committed. The marker no longer protects the copy,
		// and retention may now prune old backups.
		_ = clearPendingMigration(dataDir)
		_, _ = TrimBackups(dataDir, DefaultBackupRetention)
	}

	version, err := provider.GetDBVersion(ctx)
	if err != nil {
		return 0, fmt.Errorf("state: read migrated schema version: %w", err)
	}
	return version, nil
}
