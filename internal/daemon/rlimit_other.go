//go:build !unix

package daemon

// disableCoreDumps is a no-op where the platform has no RLIMIT_CORE.
func disableCoreDumps() error { return nil }
