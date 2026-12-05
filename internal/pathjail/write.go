package pathjail

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// tempPrefix marks a tool's temporary write file. The name stays in the
// target directory so the final rename is atomic inside one root.
const tempPrefix = ".artemis-tmp-"

// WriteAtomic replaces the target with data through a 0600 temporary file in
// the same directory: write, fchmod the handle to mode, fsync, then rename.
// Missing parent directories are created when createParents is set. On any
// failure the temporary file is removed, so the target is never partially
// written.
func (t *Target) WriteAtomic(data []byte, mode fs.FileMode, createParents bool) (os.FileInfo, error) {
	root, err := os.OpenRoot(t.RootPath)
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = root.Close() }()

	relative := filepath.FromSlash(t.Relative)
	if relative == "." || relative == string(filepath.Separator) {
		return nil, fmt.Errorf("%w: %s", ErrIsDirectory, t.Canonical)
	}
	dir := filepath.Dir(relative)
	if createParents && dir != "." {
		// MkdirAll applies the process umask to newly created directories.
		if err := root.MkdirAll(dir, 0o777); err != nil {
			return nil, mapError(err)
		}
	}

	temp := filepath.Join(dir, tempPrefix+randomSuffix())
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, mapError(err)
	}
	renamed := false
	// The removal is a no-op once the rename succeeds.
	defer func() {
		if !renamed {
			_ = root.Remove(temp)
		}
	}()

	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return nil, err
	}
	// Chmod the handle, not the path: a target swapped for a symlink cannot
	// redirect the mode change.
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return nil, err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	if err := root.Rename(temp, relative); err != nil {
		return nil, mapError(err)
	}
	renamed = true

	info, err := root.Stat(relative)
	if err != nil {
		return nil, mapError(err)
	}
	return info, nil
}

// randomSuffix returns a short unpredictable name component for a temporary
// file. The open uses O_EXCL, so a collision fails instead of overwriting.
func randomSuffix() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(buf[:])
}

// SweepTempFiles removes write temp files under root that are older than
// maxAge. A crash can leave a temp behind; the sweep runs at startup so a
// stale file never accumulates. It reports how many it removed and joins
// per-entry errors so one unreadable directory does not stop the rest.
func SweepTempFiles(root string, maxAge time.Duration) (int, error) {
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	var errs []error
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if path == root {
				return walkErr
			}
			errs = append(errs, walkErr)
			return nil
		}
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), tempPrefix) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			errs = append(errs, err)
			return nil
		}
		if info.ModTime().After(cutoff) {
			return nil
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			return nil
		}
		removed++
		return nil
	})
	if err != nil {
		errs = append(errs, err)
	}
	return removed, errors.Join(errs...)
}
