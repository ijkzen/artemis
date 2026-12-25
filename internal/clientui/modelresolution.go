package clientui

import (
	"sync"
	"time"
)

// ModelResolutionStore caches server-resolved default model pairs by key
// (key embeds config revision and catalog generation by the caller) and
// coalesces in-flight fetches. After a failed fetch it applies a cooldown
// before allowing another attempt so an unreachable server cannot cause a
// per-frame request storm. Safe for concurrent use, zero value ready.
type ModelResolutionStore struct {
	mu       sync.Mutex
	values   map[string]string
	inflight map[string]bool
	failedAt map[string]time.Time
}

// ModelResolutionRetryAfter is the cooldown after a failed resolution fetch.
const ModelResolutionRetryAfter = 5 * time.Second

func (s *ModelResolutionStore) initLocked() {
	if s.values == nil {
		s.values = make(map[string]string)
	}
	if s.inflight == nil {
		s.inflight = make(map[string]bool)
	}
	if s.failedAt == nil {
		s.failedAt = make(map[string]time.Time)
	}
}

// Lookup returns the cached resolved model pair for key when present.
func (s *ModelResolutionStore) Lookup(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.values[key]
	return v, ok
}

// Begin reports whether the caller should start an asynchronous fetch for
// key, marking it in flight when it returns true. It returns false when the
// value is already cached, a fetch is in flight, or a recent failure is still
// inside its cooldown window.
func (s *ModelResolutionStore) Begin(key string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initLocked()
	if _, ok := s.values[key]; ok || s.inflight[key] {
		return false
	}
	if t, ok := s.failedAt[key]; ok && now.Sub(t) < ModelResolutionRetryAfter {
		return false
	}
	s.inflight[key] = true
	return true
}

// Complete finishes one fetch started after Begin. A successful result is
// cached for key; a failure records the failure time for cooldown.
func (s *ModelResolutionStore) Complete(key, model string, ok bool, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initLocked()
	delete(s.inflight, key)
	if ok {
		s.values[key] = model
		delete(s.failedAt, key)
		return
	}
	s.failedAt[key] = now
}
