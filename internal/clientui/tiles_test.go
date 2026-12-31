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

// TestDeviceTitlePrioritizesManualNameThenModel proves the device tile's first
// line honors a manual rename, otherwise model > real hostname > OS name, never
// surfacing Android's bare localhost over a model.
func TestDeviceTitlePrioritizesManualNameThenModel(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name                  string
		custom                bool
		model, host, os, want string
	}{
		{"主力手机", true, "Xiaomi 17", "老张的手机", "android", "主力手机"},
		{"Android", false, "Xiaomi 17", "老张的手机", "android", "Xiaomi 17"},
		{"Phone", false, "", "phone.lan", "darwin", "phone.lan"},
		{"Android", false, "", "localhost", "android", "Android"},
		{"Mac", false, "", "LOCALHOST", "darwin", "Mac"},
		{"", false, "", "LOCALHOST", "darwin", "macOS"},
		{"This Phone", false, "", "", "android", "This Phone"},
		{"Fallback", false, "", "", "", "Fallback"},
		{"", false, "", "", "", ""},
	}
	for _, tc := range cases {
		if got := clientui.DeviceTitle(tc.name, tc.custom, tc.model, tc.host, tc.os); got != tc.want {
			t.Errorf("DeviceTitle(%+v) = %q, want %q", tc, got, tc.want)
		}
	}
}

// TestDeviceOSVersionLineOmitsHostnameSuffix proves mobile system lines carry
// OS family and release only, never a duplicated device name suffix.
func TestDeviceOSVersionLineOmitsHostnameSuffix(t *testing.T) {
	t.Parallel()

	if got := clientui.DeviceOSVersionLine("android", "17"); got != "Android 17" {
		t.Errorf("android 17 line = %q, want Android 17", got)
	}
	if got := clientui.DeviceOSVersionLine("ios", "26.1"); got != "iOS 26.1" {
		t.Errorf("ios line = %q, want iOS 26.1", got)
	}
	if got := clientui.DeviceOSVersionLine("android", "  "); got != "Android" {
		t.Errorf("missing version line = %q, want Android", got)
	}
}
