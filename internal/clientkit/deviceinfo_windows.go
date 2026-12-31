//go:build windows

package clientkit

import (
	"fmt"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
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

// platformModel reads the BIOS system product name from HKLM without spawning
// WMI/PowerShell; OEM placeholders are filtered by cleanHardwareModel.
func platformModel() string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\BIOS`, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer func() { _ = key.Close() }()
	product, _, err := key.GetStringValue("SystemProductName")
	if err != nil {
		return ""
	}
	return cleanHardwareModel(product)
}
