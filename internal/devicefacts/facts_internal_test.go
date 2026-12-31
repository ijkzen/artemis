package devicefacts

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
)

// TestApplyNativeFactsMergesPhoneFacts proves native model/version win only when
// non-empty, and Settings.Global device name replaces Android's bare localhost
// hostname without clobbering a real POSIX hostname.
func TestApplyNativeFactsMergesPhoneFacts(t *testing.T) {
	t.Parallel()

	base := clientkit.DeviceInfo{
		Os: "android", OsVersion: "16", Model: "fallback-model",
		Hostname: "localhost", ClientKind: clientkit.KindMobile,
	}
	got := applyNativeFacts(base, nativeFacts{
		Model: "  Xiaomi 17  ", OsVersion: "17", DeviceName: "老张的手机",
	})
	if got.Model != "Xiaomi 17" || got.OsVersion != "17" || got.Hostname != "老张的手机" {
		t.Errorf("merged Android facts = %+v, want marketname, release 17 and device name", got)
	}

	// A real hostname survives alongside the device name.
	base.Hostname = "phone.lan"
	got = applyNativeFacts(base, nativeFacts{Model: "Pixel 10", OsVersion: "17", DeviceName: "Pixel name"})
	if got.Hostname != "phone.lan" {
		t.Errorf("real hostname replaced: got %q, want phone.lan", got.Hostname)
	}

	// Empty native values leave the pure-Go baseline intact.
	got = applyNativeFacts(base, nativeFacts{})
	if got.Model != "fallback-model" || got.OsVersion != "16" || got.Hostname != "phone.lan" {
		t.Errorf("empty native facts clobbered baseline: %+v", got)
	}
}
