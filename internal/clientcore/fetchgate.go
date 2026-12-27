package clientcore

// FetchGate is the per-key state machine behind live settings refetch
// (ADR-0026). It turns a monotonic domain stamp into serialized, single-flight
// background fetches whose responses never apply out of order:
//
//   - Initial load: !Started starts a fetch and records the stamp at START,
//     never at completion, so an event arriving mid-flight still owes one
//     follow-up fetch.
//   - Single flight: InFlight blocks a second fetch even when events burst
//     while the first read is still on the wire. Sequential responses cannot
//     roll a newer snapshot back over an older one.
//   - Error settles: Done records the attempted stamp on failure too, so a
//     persistent failure waits for the next stamp change or a manual Reset
//     instead of hammering the server on every repaint.
//   - Reset races: Reset bumps Gen so a pre-reset read in flight finishes
//     without clearing a newer read's InFlight flag or applying stale rows.
//
// Use: zero value is ready. Store in maps keyed by server ID or workspace ID,
// copy the struct value under the shell's mutex, call Begin and store the
// updated gate back before launching the worker, then call Done inside the
// main-thread completion with the token Begin returned. Never hold the shell
// mutex across network I/O.
type FetchGate struct {
	Started  bool
	InFlight bool
	Stamp    int64
	Gen      uint64
}

// FetchToken identifies one started fetch back to Done.
type FetchToken struct {
	Gen   uint64
	Stamp int64
}

// Begin returns the updated gate, the token for the worker, and true when a
// fetch should start now at stamp. The caller must launch the worker only
// when start is true and pass the returned token to Done on completion.
func (g FetchGate) Begin(stamp int64) (next FetchGate, tok FetchToken, start bool) {
	if !g.InFlight && (!g.Started || g.Stamp != stamp) {
		g.Started = true
		g.InFlight = true
		g.Stamp = stamp
		return g, FetchToken{Gen: g.Gen, Stamp: g.Stamp}, true
	}
	return g, FetchToken{}, false
}

// Done settles the fetch named by tok. It returns the updated gate and
// whether the caller may apply the fetched payload; a pre-Reset completion
// returns false and leaves a newer attempt's state untouched.
func (g FetchGate) Done(tok FetchToken) (next FetchGate, apply bool) {
	if tok.Gen != g.Gen {
		return g, false
	}
	g.InFlight = false
	g.Stamp = tok.Stamp
	return g, true
}

// Reset invalidates any in-flight result and requests a fresh load on the
// next Begin (manual refresh buttons and page re-entry).
func (g FetchGate) Reset() FetchGate {
	return FetchGate{Gen: g.Gen + 1}
}

// BeginFetchGate updates m[key] under the caller's mutex and reports whether
// a fetch should start now with tok. Safe on a nil map (allocates it).
func BeginFetchGate(m *map[string]FetchGate, key string, stamp int64) (tok FetchToken, start bool) {
	if *m == nil {
		*m = map[string]FetchGate{}
	}
	gate, tok, start := (*m)[key].Begin(stamp)
	if start {
		(*m)[key] = gate
	}
	return tok, start
}

// DoneFetchGate settles key under the caller's mutex and reports whether the
// fetched payload may be applied. A completion arriving after the whole map
// was reset (or key removed) is discarded.
func DoneFetchGate(m *map[string]FetchGate, key string, tok FetchToken) (apply bool) {
	if *m == nil {
		return false
	}
	gate, apply := (*m)[key].Done(tok)
	(*m)[key] = gate
	return apply
}

// ResetFetchGate resets key under the caller's mutex, allocating m when nil.
func ResetFetchGate(m *map[string]FetchGate, key string) {
	if *m == nil {
		*m = map[string]FetchGate{}
	}
	(*m)[key] = (*m)[key].Reset()
}

// ResetFetchGates resets every existing key under the caller's mutex without
// dropping their generation counters, so pre-reset in-flight completions are
// still recognized and discarded by DoneFetchGate.
func ResetFetchGates(m *map[string]FetchGate) {
	if *m == nil {
		return
	}
	for key, gate := range *m {
		(*m)[key] = gate.Reset()
	}
}

// BeginForce starts a fetch at stamp for a manual refresh or explicit action,
// still respecting single-flight (a manual click during an in-flight read
// coalesces rather than opening a concurrent read).
func (g FetchGate) BeginForce(stamp int64) (next FetchGate, tok FetchToken, start bool) {
	if g.InFlight {
		return g, FetchToken{}, false
	}
	g.Started = true
	g.InFlight = true
	g.Stamp = stamp
	return g, FetchToken{Gen: g.Gen, Stamp: g.Stamp}, true
}
