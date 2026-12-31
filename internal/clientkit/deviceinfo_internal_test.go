package clientkit

import (
	"strings"
	"testing"
)

// TestDeviceNameOfPriorityAndBounds proves claim auto-naming prefers a real
// model over hostname, skips Android's localhost, falls back to the platform
// label, and never exceeds the server's 64-rune name cap.
func TestDeviceNameOfPriorityAndBounds(t *testing.T) {
	t.Parallel()

	if got := deviceNameOf(DeviceInfo{Os: "android", Model: "Xiaomi 17", Hostname: "ignored.local"}); got != "Xiaomi 17" {
		t.Errorf("model + hostname name = %q, want Xiaomi 17", got)
	}
	if got := deviceNameOf(DeviceInfo{Os: "android", Model: "  ", Hostname: "localhost"}); got != "Android" {
		t.Errorf("localhost fallback name = %q, want Android", got)
	}
	if got := deviceNameOf(DeviceInfo{Os: "darwin", Model: "System Product Name", Hostname: "mac-studio.local"}); got != "mac-studio.local" {
		t.Errorf("placeholder model fallback = %q, want hostname", got)
	}
	if got := deviceNameOf(DeviceInfo{}); got != "" {
		t.Errorf("empty DeviceInfo auto name = %q, want empty (server default)", got)
	}
	longModel := strings.Repeat("型", 80)
	if got := deviceNameOf(DeviceInfo{Os: "android", Model: longModel}); len([]rune(got)) != 64 {
		t.Errorf("long model auto name rune count = %d, want 64", len([]rune(got)))
	}
}

// TestMacModelDisplayNameMapsKnownAndKeepsUnknown proves curated identifiers
// get Apple names while unmapped models stay honest raw identifiers.
func TestMacModelDisplayNameMapsKnownAndKeepsUnknown(t *testing.T) {
	t.Parallel()

	if got := macModelDisplayName("Mac14,2"); got != "MacBook Air (M2, 2022)" {
		t.Errorf("Mac14,2 display = %q", got)
	}
	if got := macModelDisplayName(" Mac99,1 "); got != "Mac99,1" {
		t.Errorf("unmapped identifier display = %q, want trimmed raw identifier", got)
	}
}
