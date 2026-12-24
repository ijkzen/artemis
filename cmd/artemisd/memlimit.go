package main

import (
	"runtime/debug"
)

// Default memory tuning applied only to the artemisd server process. Embedded
// SDK servers (`sdk/server` calling daemon.Start directly) never call this and
// keep the host process's Go runtime defaults.
const (
	defaultServerGOGC     = 50
	defaultServerMemLimit = 192 << 20 // 192 MiB soft memory limit

	serverGCPercentEnv = "GOGC"
	serverMemLimitEnv  = "GOMEMLIMIT"
)

// applyServerMemoryDefaults applies Artemis's default GOGC (50) and GOMEMLIMIT
// (192 MiB) only when the operator did not explicitly set the corresponding
// standard Go environment variable. Explicit GOGC (including off) and GOMEMLIMIT
// values are left as the runtime already parsed them. The returned restore
// function reverts only the knobs this call changed (used on shutdown and in
// tests so process-global runtime settings never leak between callers).
func applyServerMemoryDefaults(getenv func(string) string) (restore func()) {
	var prevGC int
	appliedGC := false
	if getenv(serverGCPercentEnv) == "" {
		prevGC = debug.SetGCPercent(defaultServerGOGC)
		appliedGC = true
	}

	var prevLimit int64
	appliedLimit := false
	if getenv(serverMemLimitEnv) == "" {
		prevLimit = debug.SetMemoryLimit(defaultServerMemLimit)
		appliedLimit = true
	}

	return func() {
		if appliedGC {
			debug.SetGCPercent(prevGC)
		}
		if appliedLimit {
			debug.SetMemoryLimit(prevLimit)
		}
	}
}

func currentGCPercent() int {
	prev := debug.SetGCPercent(-1) // -1 temporarily disables GC and returns old value
	debug.SetGCPercent(prev)
	return prev
}

func currentMemLimit() int64 {
	// A non-positive argument disables the limit in SetMemoryLimit, so query by
	// setting MaxInt64 momentarily and immediately restoring the old value.
	prev := debug.SetMemoryLimit(1 << 62)
	debug.SetMemoryLimit(prev)
	return prev
}
