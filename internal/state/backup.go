package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// BackupsDirName is the state directory's pre-migration backup folder.
	BackupsDirName = "backups"
	// PendingMigrationFile names the marker that protects the backup taken
	// before a migration which has not yet completed.
	PendingMigrationFile = "pending-migration.json"
	// DefaultBackupRetention is how many pre-migration backups are kept.
	DefaultBackupRetention = 3

	backupPrefix = "pre-migrate-"
)

// PendingMigration records the backup a pending migration would need to
// restore. The marker is written before the migration runs and removed after
// it commits.
type PendingMigration struct {
	Backup    string `json:"backup"`
	From      int64  `json:"from"`
	To        int64  `json:"to"`
	StartedMs int64  `json:"startedMs"`
}

// BackupTrimReport is the structured result of enforcing backup retention.
type BackupTrimReport struct {
	Kept    []string `json:"kept"`
	Deleted []string `json:"deleted"`
	Pending string   `json:"pending,omitempty"`
}

// BackupDir returns the backup directory inside dataDir.
func BackupDir(dataDir string) string {
	return filepath.Join(dataDir, BackupsDirName)
}

// pendingMigrationPath returns the marker path inside the backup directory.
func pendingMigrationPath(dataDir string) string {
	return filepath.Join(BackupDir(dataDir), PendingMigrationFile)
}

// readPendingMigration returns the marker, or nil when none exists.
func readPendingMigration(dataDir string) (*PendingMigration, error) {
	raw, err := os.ReadFile(pendingMigrationPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("state: read pending migration marker: %w", err)
	}
	var pending PendingMigration
	if err := json.Unmarshal(raw, &pending); err != nil {
		return nil, fmt.Errorf("state: decode pending migration marker: %w", err)
	}
	return &pending, nil
}

// writePendingMigration records pending atomically so a crash cannot leave a
// half-written marker.
func writePendingMigration(dataDir string, pending PendingMigration) error {
	dir := BackupDir(dataDir)
	if err := os.MkdirAll(dir, DirMode); err != nil {
		return fmt.Errorf("state: create backup directory: %w", err)
	}
	raw, err := json.Marshal(pending)
	if err != nil {
		return fmt.Errorf("state: encode pending migration marker: %w", err)
	}
	path := pendingMigrationPath(dataDir)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, FileMode); err != nil {
		return fmt.Errorf("state: write pending migration marker: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("state: publish pending migration marker: %w", err)
	}
	return SecureFile(path)
}

// clearPendingMigration removes the marker. It is safe when none exists.
func clearPendingMigration(dataDir string) error {
	err := os.Remove(pendingMigrationPath(dataDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("state: clear pending migration marker: %w", err)
	}
	return nil
}

// backupBeforeMigration writes a VACUUM INTO copy and the marker that protects
// it from backup retention until the migration commits.
func backupBeforeMigration(ctx context.Context, db *sql.DB, dataDir string, from, to int64) (string, error) {
	dir := BackupDir(dataDir)
	if err := os.MkdirAll(dir, DirMode); err != nil {
		return "", fmt.Errorf("state: create backup directory: %w", err)
	}
	if err := SecureDir(dir); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s%d-%d.db", backupPrefix, from, time.Now().UnixNano())
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err == nil {
		return "", fmt.Errorf("state: backup %s already exists", path)
	}
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", path); err != nil {
		return "", fmt.Errorf("state: write pre-migration backup: %w", err)
	}
	if err := SecureFile(path); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	if err := writePendingMigration(dataDir, PendingMigration{
		Backup:    path,
		From:      from,
		To:        to,
		StartedMs: time.Now().UnixMilli(),
	}); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// ListBackups returns the pre-migration backups in dir, newest first.
func ListBackups(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("state: list backups: %w", err)
	}
	type backup struct {
		path    string
		modTime time.Time
	}
	var backups []backup
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, backupPrefix) || !strings.HasSuffix(name, ".db") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, fmt.Errorf("state: stat backup: %w", err)
		}
		backups = append(backups, backup{path: filepath.Join(dir, name), modTime: info.ModTime()})
	}
	sort.Slice(backups, func(i, j int) bool {
		if !backups[i].modTime.Equal(backups[j].modTime) {
			return backups[i].modTime.After(backups[j].modTime)
		}
		return backups[i].path > backups[j].path
	})
	paths := make([]string, len(backups))
	for i, backup := range backups {
		paths[i] = backup.path
	}
	return paths, nil
}

// NewestBackup returns the newest pre-migration backup path, or an empty
// string when the directory has none.
func NewestBackup(dataDir string) string {
	backups, err := ListBackups(BackupDir(dataDir))
	if err != nil || len(backups) == 0 {
		return ""
	}
	return backups[0]
}

// TrimBackups keeps the newest keep backups and always keeps the backup named
// by a pending migration marker. It returns exactly what it kept and deleted.
func TrimBackups(dataDir string, keep int) (BackupTrimReport, error) {
	if keep <= 0 {
		keep = DefaultBackupRetention
	}
	var report BackupTrimReport
	pending, err := readPendingMigration(dataDir)
	if err != nil {
		return report, err
	}
	protected := ""
	if pending != nil && pending.Backup != "" {
		protected = filepath.Clean(pending.Backup)
		report.Pending = protected
	}
	backups, err := ListBackups(BackupDir(dataDir))
	if err != nil {
		return report, err
	}
	keepSet := map[string]bool{}
	for i, path := range backups {
		if i < keep {
			keepSet[filepath.Clean(path)] = true
		}
	}
	if protected != "" {
		keepSet[protected] = true
	}
	for _, path := range backups {
		clean := filepath.Clean(path)
		if keepSet[clean] {
			report.Kept = append(report.Kept, path)
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return report, fmt.Errorf("state: delete backup %s: %w", path, err)
		}
		report.Deleted = append(report.Deleted, path)
	}
	sort.Strings(report.Kept)
	sort.Strings(report.Deleted)
	return report, nil
}
