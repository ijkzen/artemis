package pathjail

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// WriteDirect writes data to the target in place: it opens the target through
// the jail's os.Root and truncates and writes the existing file rather than
// replacing it through a temporary file and rename, matching OpenCode's
// FileMutation behavior. Missing parent directories are created when
// createParents is set.
//
// Writing in place preserves the target's inode, hard links, and permissions
// (the mode is applied with fchmod on the opened handle, never by path, so a
// target swapped for a symlink cannot redirect the mode change). The os.Root
// containment still rejects a symlink that leaves the root. A crash or kill
// mid-write can leave a partially written target; that is the accepted
// tradeoff for not creating temporary files.
func (t *Target) WriteDirect(data []byte, mode fs.FileMode, createParents bool) (os.FileInfo, error) {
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

	// Open without O_TRUNC so the handle can be fstat-ed before anything is
	// truncated: a non-regular target must never be truncated or written.
	file, err := root.OpenFile(relative, os.O_WRONLY|os.O_CREATE, mode.Perm())
	if err != nil {
		// Some platforms fail the open itself when the target is a directory;
		// classify that as ErrIsDirectory consistently with the fstat check.
		if info, statErr := root.Stat(relative); statErr == nil && info.IsDir() {
			return nil, fmt.Errorf("%w: %s", ErrIsDirectory, t.Canonical)
		}
		return nil, mapError(err)
	}

	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, mapError(err)
	}
	if info.IsDir() {
		_ = file.Close()
		return nil, fmt.Errorf("%w: %s", ErrIsDirectory, t.Canonical)
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, fmt.Errorf("pathjail: %s is not a regular file", t.Canonical)
	}

	// Chmod the handle, not the path: a target swapped for a symlink cannot
	// redirect the mode change.
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return nil, err
	}
	if err := file.Truncate(0); err != nil {
		_ = file.Close()
		return nil, err
	}
	for len(data) > 0 {
		n, writeErr := file.Write(data)
		if writeErr != nil {
			_ = file.Close()
			return nil, writeErr
		}
		if n == 0 {
			_ = file.Close()
			return nil, io.ErrShortWrite
		}
		data = data[n:]
	}

	written, statErr := file.Stat()
	closeErr := file.Close()
	if statErr != nil {
		return nil, mapError(statErr)
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return written, nil
}

// Remove removes the file at the target through the jail's os.Root. It never
// removes a non-empty directory.
func (t *Target) Remove() error {
	root, err := os.OpenRoot(t.RootPath)
	if err != nil {
		return mapError(err)
	}
	defer func() { _ = root.Close() }()

	relative := filepath.FromSlash(t.Relative)
	if relative == "." || relative == string(filepath.Separator) {
		return fmt.Errorf("%w: %s", ErrIsDirectory, t.Canonical)
	}
	return mapError(root.Remove(relative))
}
