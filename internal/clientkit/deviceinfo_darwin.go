//go:build darwin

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
