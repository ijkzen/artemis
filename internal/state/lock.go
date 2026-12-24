package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/gofrs/flock"
)

// ErrLocked reports that another server instance owns the state directory.
var ErrLocked = errors.New("state: state directory is locked by another artemisd instance")

// Lock is an exclusive advisory lock on <state>/lock. It is released on Close
// or when the process exits.
type Lock struct {
	mu      sync.Mutex
	path    string
	file    *flock.Flock
	release bool
}

// AcquireLock takes the single-instance lock for dir without blocking.
func AcquireLock(dir string) (*Lock, error) {
	path := filepath.Join(dir, "lock")
	file := flock.New(path)
	ok, err := file.TryLock()
	if err != nil {
		return nil, fmt.Errorf("state: lock %s: %w", path, err)
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrLocked, path)
	}
	if err := os.Chmod(path, FileMode); err != nil {
		_ = file.Unlock()
		return nil, fmt.Errorf("state: secure lock file: %w", err)
	}
	return &Lock{path: path, file: file, release: true}, nil
}

// Held reports whether this Lock still holds the exclusive lock.
func (l *Lock) Held() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.release
}

// Close releases the lock. It is idempotent.
func (l *Lock) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.release {
		return nil
	}
	l.release = false
	if err := l.file.Unlock(); err != nil {
		return fmt.Errorf("state: release lock %s: %w", l.path, err)
	}
	return nil
}
