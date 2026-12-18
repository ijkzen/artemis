//go:build windows

package clientkit

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// platformOSVersion reports the Windows build, for example `10.0.19045`.
// A failure leaves the version empty: the version is best effort.
func platformOSVersion() string {
	var info windows.OsVersionInfo
	if err := windows.RtlGetVersion(&info); err != nil {
		return ""
	}
	return fmt.Sprintf("%d.%d.%d", info.MajorVersion, info.MinorVersion, info.BuildNumber)
}
