//go:build linux && !android

package clientkit

import (
	"os"
	"strings"
)

// platformOSVersion reads the VERSION_ID of /etc/os-release, for example
// `22.04`. A missing file or field leaves the version empty: the version is
// best effort.
func platformOSVersion() string {
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		value, found := strings.CutPrefix(line, "VERSION_ID=")
		if !found {
			continue
		}
		return strings.Trim(strings.TrimSpace(value), `"`)
	}
	return ""
}

// platformModel reads the board's public DMI product name (world-readable in
// sysfs; serial numbers are not read and stay root-only).
func platformModel() string {
	data, err := os.ReadFile("/sys/class/dmi/id/product_name")
	if err != nil {
		return ""
	}
	return cleanHardwareModel(string(data))
}
