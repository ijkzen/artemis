package clientui_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientui"
)

// DevicePlatformLine names the OS, version and real hostname for the device
// tile, and drops the bare "localhost" placeholder Android reports.
func TestDevicePlatformLineFormatsOSAndDropsLocalhost(t *testing.T) {
	t.Parallel()

	cases := []struct {
		os, version, host, want string
	}{
		{"darwin", "15.2", "phone.local", "macOS 15.2 · phone.local"},
		{"android", "15", "localhost", "Android 15"},
		{"windows", "", "studio", "Windows · studio"},
		{"", "", "", ""},
	}
	for _, tc := range cases {
		if got := clientui.DevicePlatformLine(tc.os, tc.version, tc.host); got != tc.want {
			t.Errorf("DevicePlatformLine(%q, %q, %q) = %q, want %q", tc.os, tc.version, tc.host, got, tc.want)
		}
	}
}
