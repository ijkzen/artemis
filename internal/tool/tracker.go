package tool

import (
	"os"
	"sync"
)

// Identity is the file identity observed at a successful read. It is the
// advisory input to read-before-write: a later write fails with file_changed
// when the identity moved.
type Identity struct {
	Size  int64
	ModNs int64
	// Device and Inode are zero where the platform does not expose them.
	Device uint64
	Inode  uint64
}

// Tracker is the session-scoped, memory-only map from canonical path to the
// identity observed at the last successful read. It is deliberately not
// durable: a restart or a fork starts without one and must read again.
type Tracker struct {
	mu       sync.Mutex
	sessions map[string]map[string]Identity
}

// NewTracker returns an empty tracker.
func NewTracker() *Tracker {
	return &Tracker{sessions: map[string]map[string]Identity{}}
}

// Record stores the identity of a successful read.
func (t *Tracker) Record(sessionID, canonical string, info os.FileInfo) {
	if t == nil || info == nil {
		return
	}
	identity := identityOf(info)
	t.mu.Lock()
	defer t.mu.Unlock()
	files := t.sessions[sessionID]
	if files == nil {
		files = map[string]Identity{}
		t.sessions[sessionID] = files
	}
	files[canonical] = identity
}

// Lookup returns the identity recorded for canonical, if any.
func (t *Tracker) Lookup(sessionID, canonical string) (Identity, bool) {
	if t == nil {
		return Identity{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	identity, ok := t.sessions[sessionID][canonical]
	return identity, ok
}
