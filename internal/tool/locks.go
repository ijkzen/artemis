package tool

import (
	"sort"
	"sync"
)

// PathLocks is a process-local keyed read/write mutex. Write, edit, and patch
// hold the exclusive lock for one canonical path across their whole
// read/check/write transaction; read holds the shared read lock across its
// open-and-read transaction so a concurrent mutation cannot tear a page.
// Locks are never held while a permission ask waits.
type PathLocks struct {
	mu    sync.Mutex
	keyed map[string]*pathLock
}

// pathLock is one key's mutex with a waiter count, so the map does not grow
// with every path a session has ever touched.
type pathLock struct {
	mu   sync.RWMutex
	refs int
}

// NewPathLocks returns an empty lock set.
func NewPathLocks() *PathLocks {
	return &PathLocks{keyed: map[string]*pathLock{}}
}

// Lock blocks until the key is free and returns its unlock function.
func (l *PathLocks) Lock(key string) func() {
	if l == nil {
		return func() {}
	}
	l.mu.Lock()
	entry := l.keyed[key]
	if entry == nil {
		entry = &pathLock{}
		l.keyed[key] = entry
	}
	entry.refs++
	l.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(l.keyed, key)
		}
		l.mu.Unlock()
	}
}

// RLock blocks while a writer holds key, admits other readers concurrently,
// and returns its unlock function. A nil PathLocks is a no-op.
func (l *PathLocks) RLock(key string) func() {
	if l == nil {
		return func() {}
	}
	l.mu.Lock()
	entry := l.keyed[key]
	if entry == nil {
		entry = &pathLock{}
		l.keyed[key] = entry
	}
	entry.refs++
	l.mu.Unlock()

	entry.mu.RLock()
	return func() {
		entry.mu.RUnlock()
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(l.keyed, key)
		}
		l.mu.Unlock()
	}
}

// LockAll locks every distinct key in sorted order and returns a single unlock
// function that releases them in reverse order. Sorting makes concurrent
// multi-path holders such as patch deadlock-free even when their path orders
// differ.
func (l *PathLocks) LockAll(keys []string) func() {
	if l == nil || len(keys) == 0 {
		return func() {}
	}
	ordered := make([]string, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		if !seen[key] {
			seen[key] = true
			ordered = append(ordered, key)
		}
	}
	sort.Strings(ordered)
	unlocks := make([]func(), len(ordered))
	for i, key := range ordered {
		unlocks[i] = l.Lock(key)
	}
	return func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}
}
