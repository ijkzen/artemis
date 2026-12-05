// Package logging provides the bounded file writer behind artemisd's logs.
//
// A server writes at most a fixed number of segments of a fixed size, so a
// long-running process cannot fill the state directory with logs. Rotation
// happens before a write that would exceed the segment size; the newest
// segment is artemisd.log and archives are artemisd.log.1 through
// artemisd.log.<keep-1>.
package logging

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/ijkzen/artemis/internal/state"
)

// DefaultSegmentBytes is the maximum size of one log segment.
const DefaultSegmentBytes int64 = 10 << 20 // 10 MiB

// DefaultSegments is the number of segments kept, including the current one.
const DefaultSegments = 5

// Writer is a size-bounded, rotating log file. It is safe for concurrent use.
type Writer struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	keep     int
	file     *os.File
	size     int64
	closed   bool
}

// Open creates or appends to path, rotating it when it would exceed maxBytes.
// A non-positive maxBytes uses DefaultSegmentBytes; keep below two uses
// DefaultSegments. Directories are created 0700 and the file is 0600.
func Open(path string, maxBytes int64, keep int) (*Writer, error) {
	if path == "" {
		return nil, errors.New("logging: empty log path")
	}
	if maxBytes <= 0 {
		maxBytes = DefaultSegmentBytes
	}
	if keep < 2 {
		keep = DefaultSegments
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, state.DirMode); err != nil {
		return nil, fmt.Errorf("logging: create log directory: %w", err)
	}
	if err := state.SecureDir(dir); err != nil {
		return nil, err
	}
	writer := &Writer{path: path, maxBytes: maxBytes, keep: keep}
	if err := writer.openLocked(); err != nil {
		return nil, err
	}
	return writer, nil
}

func (w *Writer) openLocked() error {
	file, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, state.FileMode)
	if err != nil {
		return fmt.Errorf("logging: open log: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return fmt.Errorf("logging: stat log: %w", err)
	}
	if err := state.SecureFile(w.path); err != nil {
		_ = file.Close()
		return err
	}
	w.file = file
	w.size = info.Size()
	return nil
}

// Write appends p, rotating first when the segment is non-empty and the write
// would overflow it. A single write larger than a segment is allowed to
// exceed the bound once; the next write rotates it away.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, errors.New("logging: write to a closed log")
	}
	if w.size > 0 && w.size+int64(len(p)) > w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	if err != nil {
		return n, fmt.Errorf("logging: write log: %w", err)
	}
	return n, nil
}

// rotateLocked retires the current segment and opens a fresh one.
func (w *Writer) rotateLocked() error {
	if err := w.file.Close(); err != nil {
		return fmt.Errorf("logging: close log segment: %w", err)
	}
	last := w.path + "." + strconv.Itoa(w.keep-1)
	if err := os.Remove(last); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("logging: remove oldest log segment: %w", err)
	}
	for i := w.keep - 2; i >= 1; i-- {
		from := w.path + "." + strconv.Itoa(i)
		to := w.path + "." + strconv.Itoa(i+1)
		if err := os.Rename(from, to); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("logging: rotate log segment: %w", err)
		}
	}
	if err := os.Rename(w.path, w.path+".1"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("logging: archive log segment: %w", err)
	}
	w.size = 0
	return w.openLocked()
}

// Close flushes and closes the current segment. It is idempotent.
func (w *Writer) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.file == nil {
		return nil
	}
	syncErr := w.file.Sync()
	closeErr := w.file.Close()
	w.file = nil
	return errors.Join(syncErr, closeErr)
}
