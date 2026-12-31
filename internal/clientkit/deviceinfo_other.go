//go:build !darwin && !linux && !windows

package clientkit

// platformOSVersion has no reader for this platform: the version stays
// empty, the facts it cannot collect are best effort.
func platformOSVersion() string { return "" }

func platformModel() string { return "" }
