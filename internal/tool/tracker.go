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

// maxTrackedFilesPerSession bounds one session's recorded file identities.
// When a session attempts to record a new path at the cap, its whole map is
// replaced with the new entry. That drops earlier entries, which fails closed:
// a later write or edit for a dropped path sees no recorded read and asks the
// model to read the file again instead of weakening read-before-write or
// file_changed.
const maxTrackedFilesPerSession = 4096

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

// Record stores the identity of a successful read. A session's map is capped
// at maxTrackedFilesPerSession: recording a new path at the cap clears the
// session's earlier records and records only the new path. Updating an
// already-recorded path never trips the cap or clears other entries.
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
	if _, known := files[canonical]; !known && len(files) >= maxTrackedFilesPerSession {
		// Fail closed instead of evicting one entry: a dropped record means
		// the next write or edit must read the file again.
		files = map[string]Identity{}
		t.sessions[sessionID] = files
	}
	files[canonical] = identity
}

// DeleteSession forgets every file identity recorded for one session. It is
// called when a session is deleted so the tracker does not retain its paths.
func (t *Tracker) DeleteSession(sessionID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sessions, sessionID)
}

// DeleteSessions forgets every file identity recorded for each session.
func (t *Tracker) DeleteSessions(sessionIDs []string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, sessionID := range sessionIDs {
		delete(t.sessions, sessionID)
	}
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
