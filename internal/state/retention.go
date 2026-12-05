package state

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DeleteUnreferencedAttachments removes uploads that were never bound to a
// message and are older than createdBeforeMs. References are rechecked inside
// the write transaction, so an admission racing the sweep wins. The blobs are
// left for ReclaimBlobs; a shared blob survives as long as another attachment
// row names it.
func (s *Store) DeleteUnreferencedAttachments(ctx context.Context, createdBeforeMs int64) ([]string, error) {
	s.blobMu.Lock()
	defer s.blobMu.Unlock()

	var deleted []string
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		rows, err := w.tx.QueryContext(ctx, `
			SELECT a.id FROM attachments a
			WHERE a.created_ms < ?
			  AND NOT EXISTS (SELECT 1 FROM attachment_refs r WHERE r.attachment_id = a.id)
			ORDER BY a.id`, createdBeforeMs)
		if err != nil {
			return fmt.Errorf("state: list unreferenced attachments: %w", err)
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return fmt.Errorf("state: read unreferenced attachment: %w", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("state: list unreferenced attachments: %w", err)
		}
		_ = rows.Close()
		for _, id := range ids {
			if _, err := w.tx.ExecContext(ctx,
				`DELETE FROM attachments WHERE id = ?`, id); err != nil {
				return fmt.Errorf("state: delete unreferenced attachment: %w", err)
			}
			deleted = append(deleted, id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(deleted)
	return deleted, nil
}

// ReclaimBlobs deletes blob files that no attachment row names and whose
// modification time is older than modifiedBefore. The age floor protects an
// upload whose blob was published but whose row has not committed yet.
func (s *Store) ReclaimBlobs(ctx context.Context, modifiedBefore time.Time) ([]string, error) {
	s.blobMu.Lock()
	defer s.blobMu.Unlock()

	referenced, err := s.referencedDigests(ctx)
	if err != nil {
		return nil, err
	}
	root := filepath.Join(s.Blobs.Root(), "sha256")
	var deleted []string
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if len(name) != 64 || !isLowerHex(name) {
			return nil
		}
		if referenced[name] {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		if info.ModTime().After(modifiedBefore) {
			return nil
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			// A blob already open on Windows cannot be removed; it is still
			// unreferenced and the next sweep retries.
			return nil
		}
		deleted = append(deleted, path)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("state: reclaim blobs: %w", err)
	}
	sort.Strings(deleted)
	return deleted, nil
}

// referencedDigests returns every blob digest an attachment row names.
func (s *Store) referencedDigests(ctx context.Context) (map[string]bool, error) {
	rows, err := s.Read.QueryContext(ctx, `SELECT DISTINCT sha256 FROM attachments`)
	if err != nil {
		return nil, fmt.Errorf("state: list referenced blobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	referenced := map[string]bool{}
	for rows.Next() {
		var digest string
		if err := rows.Scan(&digest); err != nil {
			return nil, fmt.Errorf("state: read referenced blob: %w", err)
		}
		referenced[strings.ToLower(digest)] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list referenced blobs: %w", err)
	}
	return referenced, nil
}

func isLowerHex(value string) bool {
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// decodeDigest parses an attachment's lowercase hex digest.
func decodeDigest(value string) (Hash, error) {
	var hash Hash
	decoded, err := hex.DecodeString(value)
	if err != nil || len(decoded) != len(hash) {
		return hash, fmt.Errorf("state: malformed blob digest %q", value)
	}
	copy(hash[:], decoded)
	return hash, nil
}
