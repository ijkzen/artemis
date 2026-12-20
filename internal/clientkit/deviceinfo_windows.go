//go:build windows

package clientkit

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// platformOSVersion reports the Windows build, for example `10.0.19045`.
// A failure leaves the version empty: the version is best effort.
func platformOSVersion() string {
	// x/sys v0.50's RtlGetVersion calls ntdll itself and always succeeds per
	// its docs; a nil return is the only failure shape.
	info := windows.RtlGetVersion()
	if info == nil {
		return ""
	}
	return fmt.Sprintf("%d.%d.%d", info.MajorVersion, info.MinorVersion, info.BuildNumber)
}
