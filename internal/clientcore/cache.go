package clientcore

import (
	"sync"

	"github.com/ijkzen/artemis/internal/ringbuf"
	"github.com/ijkzen/artemis/protocol"
)

// CacheKind names one of the documented caches memory pressure drops, in
// the documented order: images first, then markdown layouts, then previews.
type CacheKind string

const (
	CacheImage    CacheKind = "image"
	CacheMarkdown CacheKind = "markdown"
	CachePreview  CacheKind = "preview"
)

// cacheOrder is the documented eviction order under memory pressure.
var cacheOrder = []CacheKind{CacheImage, CacheMarkdown, CachePreview}

// cacheEntry is one cached UI artifact: an image decode, a rendered markdown
// layout, or a preview. The value is opaque to the core; the declared size
// is what the budget counts.
type cacheEntry struct {
	key    string
	kind   CacheKind
	size   int64
	value  any
	placed int64 // monotonic placement counter, for oldest-first eviction
}

// cacheStore is the byte-budgeted global cache. It is not safe for
// concurrent use; the core's mutex covers it.
type cacheStore struct {
	entries []cacheEntry
	bytes   int64
	next    int64
}

// put adds or replaces an entry and evicts past the budget: the documented
// caches drop first, oldest within a kind.
func (c *cacheStore) put(key string, kind CacheKind, size int64, value any, budget int64) {
	c.remove(key)
	c.next++
	c.entries = append(c.entries, cacheEntry{key: key, kind: kind, size: size, value: value, placed: c.next})
	c.bytes += size
	for c.bytes > budget && len(c.entries) > 0 {
		if !c.dropOldestOf(cacheOrder) {
			// Every remaining entry is of an undocumented kind; drop the
			// oldest of those too, so the budget always holds.
			c.dropOldest()
		}
	}
}

// get returns one entry's value.
func (c *cacheStore) get(key string) (any, bool) {
	for i, entry := range c.entries {
		if entry.key == key {
			// Touch the entry so it outlives its neighbors at the next
			// eviction.
			c.next++
			c.entries[i].placed = c.next
			return entry.value, true
		}
	}
	return nil, false
}

// remove drops one entry by key.
func (c *cacheStore) remove(key string) {
	kept := c.entries[:0]
	for _, entry := range c.entries {
		if entry.key == key {
			c.bytes -= entry.size
			continue
		}
		kept = append(kept, entry)
	}
	c.entries = kept
}

// dropOldestOf evicts the oldest entry of the first kind in order that has
// one, and reports whether it did.
func (c *cacheStore) dropOldestOf(order []CacheKind) bool {
	for _, kind := range order {
		oldest := -1
		for i, entry := range c.entries {
			if entry.kind != kind {
				continue
			}
			if oldest < 0 || entry.placed < c.entries[oldest].placed {
				oldest = i
			}
		}
		if oldest >= 0 {
			c.bytes -= c.entries[oldest].size
			c.entries = append(c.entries[:oldest], c.entries[oldest+1:]...)
			return true
		}
	}
	return false
}

// dropOldest evicts the single oldest entry of any kind.
func (c *cacheStore) dropOldest() {
	oldest := 0
	for i, entry := range c.entries {
		if entry.placed < c.entries[oldest].placed {
			oldest = i
		}
	}
	c.bytes -= c.entries[oldest].size
	c.entries = append(c.entries[:oldest], c.entries[oldest+1:]...)
}

// CachePut stores one cache artifact under a key, replacing any entry with
// the same key. The caller declares the artifact's size, which is what the
// documented budget counts. Past the budget the documented caches drop
// first, oldest within a kind.
func (c *Core) CachePut(key string, kind CacheKind, size int64, value any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cache.put(key, kind, size, value, c.limits.CacheBytes)
	c.changedLocked()
}

// CacheGet returns one cached artifact.
func (c *Core) CacheGet(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cache.get(key)
}

// CacheDrop drops one cached artifact.
func (c *Core) CacheDrop(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cache.remove(key)
	c.changedLocked()
}

// MemoryPressure drops the documented caches in the documented order —
// images, markdown layouts, previews — and then the projections of any
// unfocused session that still hold content. Focus loss already drops
// unfocused projections, so the last pass is a safety net that keeps the
// documented promise even when a projection outlived its focus.
func (c *Core) MemoryPressure() {
	c.mu.Lock()
	for _, kind := range cacheOrder {
		kept := c.cache.entries[:0]
		for _, entry := range c.cache.entries {
			if entry.kind == kind {
				c.cache.bytes -= entry.size
				continue
			}
			kept = append(kept, entry)
		}
		c.cache.entries = kept
	}
	// Unfocused state: every attached server drops the projections of the
	// sessions it is not keeping synchronized.
	servers := make([]*ServerCore, 0, len(c.servers))
	for _, server := range c.servers {
		servers = append(servers, server)
	}
	c.mu.Unlock()
	for _, server := range servers {
		server.dropUnfocusedState()
	}
	c.changed()
}

// dropUnfocusedState drops every non-focused session's projection on the
// owner goroutine, keeping the summaries.
func (s *ServerCore) dropUnfocusedState() {
	s.enqueue(func() {
		s.mu.Lock()
		dropped := false
		for id := range s.sessions {
			if !s.isFocused(id) {
				delete(s.sessions, id)
				dropped = true
			}
		}
		for id := range s.syncErrors {
			if !s.isFocused(id) {
				delete(s.syncErrors, id)
			}
		}
		s.mu.Unlock()
		if dropped {
			s.core.changed()
		}
	})
}

// ptyKey names one client PTY ring.
type ptyKey struct {
	server string
	pty    protocol.ID
}

// PTYBuffer is one attached PTY's replay ring. Detaching it from the core
// does not invalidate the handle: the ring keeps its own lock and its
// content until its last reader drops it.
type PTYBuffer struct {
	mu   sync.Mutex
	ring *ringbuf.Buffer
}

// Write appends output to the ring, dropping the oldest bytes once it is
// full.
func (b *PTYBuffer) Write(p []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, _ = b.ring.Write(p)
}

// Bytes returns the retained replay text in order.
func (b *PTYBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ring.Bytes()
}

// Len reports how many bytes the ring retains.
func (b *PTYBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ring.Len()
}

// ptyStore is the bounded table of PTY replay rings, oldest-first eviction.
type ptyStore struct {
	rings map[ptyKey]*PTYBuffer
	order []ptyKey
}

// open returns the ring for one PTY, opening it when absent. Past the
// documented ring count the oldest ring drops.
func (p *ptyStore) open(server string, id protocol.ID, ringBytes, rings int) *PTYBuffer {
	if p.rings == nil {
		p.rings = map[ptyKey]*PTYBuffer{}
	}
	key := ptyKey{server, id}
	if ring, ok := p.rings[key]; ok {
		for i, candidate := range p.order {
			if candidate == key {
				// Touch: the ring moves to the newest position, so a ring in
				// use outlives idle ones.
				p.order = append(append(p.order[:i], p.order[i+1:]...), key)
				break
			}
		}
		return ring
	}
	ring := &PTYBuffer{ring: ringbuf.New(int(ringBytes))}
	p.rings[key] = ring
	p.order = append(p.order, key)
	for len(p.order) > rings {
		oldest := p.order[0]
		p.order = p.order[1:]
		delete(p.rings, oldest)
	}
	return ring
}

// drop forgets one ring.
func (p *ptyStore) drop(server string, id protocol.ID) {
	key := ptyKey{server, id}
	delete(p.rings, key)
	for i, candidate := range p.order {
		if candidate == key {
			p.order = append(p.order[:i], p.order[i+1:]...)
			break
		}
	}
}

// dropServer forgets one server's rings.
func (p *ptyStore) dropServer(server string) {
	for key := range p.rings {
		if key.server == server {
			delete(p.rings, key)
		}
	}
	kept := p.order[:0]
	for _, key := range p.order {
		if key.server != server {
			kept = append(kept, key)
		}
	}
	p.order = kept
}

// PTY returns the replay ring for one attached PTY, opening it when absent.
// The documented ring bounds apply: four rings per app, 1 MiB each; opening
// past the count drops the least recently used ring. Mobile returns
// ErrPTYDisabled because its profile keeps no PTY rings.
func (c *Core) PTY(serverID string, id protocol.ID) (*PTYBuffer, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.limits.DisablePTY {
		return nil, ErrPTYDisabled
	}
	if _, ok := c.servers[serverID]; !ok {
		return nil, ErrUnknownServer
	}
	return c.ptys.open(serverID, id, int(c.limits.PTYRingBytes), c.limits.PTYRings), nil
}

// DropPTY forgets one PTY ring, the way detaching the PTY does.
func (c *Core) DropPTY(serverID string, id protocol.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ptys.drop(serverID, id)
	c.changedLocked()
}
