//go:build darwin && !ios

package clientkit

import "syscall"

// platformOSVersion reads the macOS product version, for example `15.2`.
// A failure leaves the field empty: the version is best effort.
func platformOSVersion() string {
	version, err := syscall.Sysctl("kern.osproductversion")
	if err != nil {
		return ""
	}
	return version
}

// platformModel reads hw.model and maps known identifiers to their Apple
// model names; an unmapped identifier (for example a newer Mac) is shown as-is
// rather than replaced by a guessed label.
func platformModel() string {
	identifier, err := syscall.Sysctl("hw.model")
	if err != nil {
		return ""
	}
	return macModelDisplayName(identifier)
}
