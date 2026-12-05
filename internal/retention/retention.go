// Package retention enforces the state directory's bounded storage.
//
// It runs at server startup and on a bounded timer: stale staging files,
// expired tool output, attachments that were uploaded but never sent, blob
// files no attachment names, and old pre-migration backups are removed. The
// snapshot manager contributes snapshot-object retention through an injected
// collector. Every step is best effort and reports what it removed, so one
// unavailable directory cannot stop the rest of the sweep.
package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/state"
)

// Retention defaults from the storage model.
const (
	// DefaultToolOutputAge keeps tool output and job logs for seven days.
	DefaultToolOutputAge = 7 * 24 * time.Hour
	// DefaultUnreferencedAttachmentTTL keeps an uploaded but never sent
	// attachment, and an unreferenced blob, for 24 hours.
	DefaultUnreferencedAttachmentTTL = 24 * time.Hour
	// DefaultStaleTempAge keeps a staging file for one hour: it may belong to
	// an operation that is still running.
	DefaultStaleTempAge = time.Hour
	// DefaultBackupKeep is how many pre-migration backups survive.
	DefaultBackupKeep = state.DefaultBackupRetention
)

// SnapshotCollector enforces snapshot-object retention. The snapshot manager
// implements it; a nil collector disables that step.
type SnapshotCollector interface {
	GC(ctx context.Context, store *state.Store) error
}

// Options configures a Sweeper.
type Options struct {
	// Dir is the state directory.
	Dir string
	// Store is the open state store. It is required.
	Store *state.Store
	// Snapshots enforces snapshot retention. Nil skips that step.
	Snapshots SnapshotCollector
	// Logger receives diagnostics. Nil means slog.Default.
	Logger *slog.Logger
	// Now supplies the clock; nil uses time.Now.
	Now func() time.Time
	// ToolOutputAge overrides DefaultToolOutputAge; zero uses the default and
	// a negative value disables the step.
	ToolOutputAge time.Duration
	// UnreferencedAttachmentTTL overrides DefaultUnreferencedAttachmentTTL;
	// zero uses the default and a negative value disables the step.
	UnreferencedAttachmentTTL time.Duration
	// StaleTempAge overrides DefaultStaleTempAge; zero uses the default and a
	// negative value disables the step.
	StaleTempAge time.Duration
	// BackupKeep overrides DefaultBackupKeep.
	BackupKeep int
}

// Report is the structured result of one sweep.
type Report struct {
	TempFilesRemoved   int      `json:"tempFilesRemoved"`
	ToolOutputRemoved  int      `json:"toolOutputRemoved"`
	AttachmentsDeleted int      `json:"attachmentsDeleted"`
	BlobsDeleted       int      `json:"blobsDeleted"`
	BackupsDeleted     int      `json:"backupsDeleted"`
	BackupsKept        int      `json:"backupsKept"`
	SnapshotsCollected bool     `json:"snapshotsCollected"`
	Errors             []string `json:"errors,omitempty"`
}

// Sweeper performs retention sweeps against one state directory and store.
type Sweeper struct {
	dir        string
	store      *state.Store
	snapshots  SnapshotCollector
	log        *slog.Logger
	now        func() time.Time
	toolAge    time.Duration
	attachTTL  time.Duration
	tempAge    time.Duration
	backupKeep int
}

// New validates opts and returns a sweeper.
func New(opts Options) (*Sweeper, error) {
	if opts.Dir == "" {
		return nil, errors.New("retention: Options.Dir is required")
	}
	if opts.Store == nil {
		return nil, errors.New("retention: Options.Store is required")
	}
	dir, err := filepath.Abs(opts.Dir)
	if err != nil {
		return nil, fmt.Errorf("retention: resolve state directory: %w", err)
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	toolAge := opts.ToolOutputAge
	if toolAge == 0 {
		toolAge = DefaultToolOutputAge
	}
	attachTTL := opts.UnreferencedAttachmentTTL
	if attachTTL == 0 {
		attachTTL = DefaultUnreferencedAttachmentTTL
	}
	tempAge := opts.StaleTempAge
	if tempAge == 0 {
		tempAge = DefaultStaleTempAge
	}
	backupKeep := opts.BackupKeep
	if backupKeep <= 0 {
		backupKeep = DefaultBackupKeep
	}
	return &Sweeper{
		dir: dir, store: opts.Store, snapshots: opts.Snapshots, log: logger,
		now: now, toolAge: toolAge, attachTTL: attachTTL, tempAge: tempAge,
		backupKeep: backupKeep,
	}, nil
}

// Sweep runs one retention pass. Individual failures are collected in the
// report and logged; only a cancelled context stops the pass.
func (s *Sweeper) Sweep(ctx context.Context) (Report, error) {
	var report Report
	now := s.now()
	if err := ctx.Err(); err != nil {
		return report, err
	}

	if s.tempAge >= 0 {
		cutoff := now.Add(-s.tempAge)
		report.TempFilesRemoved += s.removeStale(ctx, s.dir, cutoff, stateTempName)
		report.TempFilesRemoved += s.removeStale(ctx,
			filepath.Join(s.dir, "blobs", "tmp"), cutoff, func(string) bool { return true })
		report.TempFilesRemoved += s.removeStaleTree(ctx,
			filepath.Join(s.dir, "snapshots"), cutoff, snapshotTempName)
		if err := ctx.Err(); err != nil {
			return report, err
		}
	}

	if s.toolAge >= 0 {
		report.ToolOutputRemoved += s.removeStale(ctx,
			filepath.Join(s.dir, "tool-output"), now.Add(-s.toolAge), func(string) bool { return true })
		if err := ctx.Err(); err != nil {
			return report, err
		}
	}

	if s.attachTTL >= 0 {
		attachments, err := s.store.DeleteUnreferencedAttachments(ctx, now.Add(-s.attachTTL).UnixMilli())
		if err != nil {
			s.fail(&report, "delete unreferenced attachments", err)
		} else {
			report.AttachmentsDeleted = len(attachments)
		}
		blobs, err := s.store.ReclaimBlobs(ctx, now.Add(-s.attachTTL))
		if err != nil {
			s.fail(&report, "reclaim blobs", err)
		} else {
			report.BlobsDeleted = len(blobs)
		}
		if err := ctx.Err(); err != nil {
			return report, err
		}
	}

	if s.backupKeep > 0 {
		trim, err := state.TrimBackups(s.dir, s.backupKeep)
		if err != nil {
			s.fail(&report, "trim backups", err)
		} else {
			report.BackupsDeleted = len(trim.Deleted)
			report.BackupsKept = len(trim.Kept)
		}
	}

	if s.snapshots != nil {
		if err := s.snapshots.GC(ctx, s.store); err != nil {
			if ctx.Err() != nil {
				return report, ctx.Err()
			}
			s.fail(&report, "collect snapshots", err)
		} else {
			report.SnapshotsCollected = true
		}
	}

	if len(report.Errors) > 0 {
		s.log.Warn("retention: sweep completed with errors",
			"temp", report.TempFilesRemoved, "tool_output", report.ToolOutputRemoved,
			"attachments", report.AttachmentsDeleted, "blobs", report.BlobsDeleted,
			"backups", report.BackupsDeleted, "errors", report.Errors)
	} else {
		s.log.Info("retention: sweep complete",
			"temp", report.TempFilesRemoved, "tool_output", report.ToolOutputRemoved,
			"attachments", report.AttachmentsDeleted, "blobs", report.BlobsDeleted,
			"backups", report.BackupsDeleted)
	}
	return report, nil
}

func (s *Sweeper) fail(report *Report, step string, err error) {
	report.Errors = append(report.Errors, step+": "+err.Error())
}

// stateTempName matches the staging files the state directory writes directly.
func stateTempName(name string) bool {
	return strings.HasPrefix(name, ".attachment-") ||
		strings.HasPrefix(name, ".import-") ||
		strings.HasPrefix(name, ".shadow-") ||
		strings.HasSuffix(name, ".tmp")
}

// snapshotTempName matches temporary indexes inside snapshot object databases.
func snapshotTempName(name string) bool {
	return strings.HasPrefix(name, "index-") || strings.HasPrefix(name, ".artemis-tmp-")
}

// removeStale deletes matching regular files older than cutoff in one
// directory. Missing directories are not an error.
func (s *Sweeper) removeStale(ctx context.Context, dir string, cutoff time.Time, match func(string) bool) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.log.Warn("retention: read directory", "dir", dir, "error", err)
		}
		return 0
	}
	removed := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return removed
		}
		if entry.IsDir() || !match(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			// An open file on Windows is retried by the next sweep.
			s.log.Warn("retention: remove stale file", "path", path, "error", err)
			continue
		}
		removed++
	}
	return removed
}

// removeStaleTree deletes matching files anywhere under root.
func (s *Sweeper) removeStaleTree(ctx context.Context, root string, cutoff time.Time, match func(string) bool) int {
	removed := 0
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() || !match(entry.Name()) {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			return nil
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.log.Warn("retention: remove stale file", "path", path, "error", err)
			return nil
		}
		removed++
		return nil
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		s.log.Warn("retention: walk snapshots", "root", root, "error", err)
	}
	return removed
}
