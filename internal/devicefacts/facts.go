// Package devicefacts bridges MyGo's mobile native plugin to clientkit's
// device facts. clientkit itself must not import MyGo (depguard), so the
// mobile shell injects this enriched provider for claim and live reporting.
package devicefacts

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"github.com/ijkzen/artemis/internal/clientkit"
)

const pluginID = "artemis_device_facts"

type nativeFacts struct {
	Model      string `json:"model"`
	OsVersion  string `json:"osVersion"`
	DeviceName string `json:"deviceName"`
}

var cache struct {
	mu    sync.Mutex
	facts nativeFacts
	ok    bool
}

// Local returns the local device's reported facts. On desktop it is the pure-Go
// clientkit.LocalDeviceInfo; on phones it enriches that baseline with the native
// plugin's marketing model, OS version, and user-set device name, cached in
// process so reconnects do not cross JNI/IPC again. Safe to call from background
// goroutines only (mygo.Native.Call blocks until the UI-thread plugin answers).
func Local(clientKind string) clientkit.DeviceInfo {
	info := clientkit.LocalDeviceInfo(clientKind)
	if runtime.GOOS != "android" && runtime.GOOS != "ios" {
		return info
	}
	native, ok := readNative()
	if !ok {
		return info
	}
	return applyNativeFacts(info, native)
}

func applyNativeFacts(info clientkit.DeviceInfo, native nativeFacts) clientkit.DeviceInfo {
	if model := strings.TrimSpace(native.Model); model != "" {
		info.Model = model
	}
	if osVersion := strings.TrimSpace(native.OsVersion); osVersion != "" {
		info.OsVersion = osVersion
	}
	// Prefer a real POSIX hostname when one exists; on Android uname reports
	// "localhost", where the Settings.Global device name is the useful name.
	hostname := strings.TrimSpace(info.Hostname)
	if hostname == "" || strings.EqualFold(hostname, "localhost") {
		if deviceName := strings.TrimSpace(native.DeviceName); deviceName != "" {
			info.Hostname = deviceName
		}
	}
	return info
}

func readNative() (nativeFacts, bool) {
	if !mygo.Native(pluginID).Available() {
		return nativeFacts{}, false
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.ok {
		return cache.facts, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var out nativeFacts
	if err := mygo.Native(pluginID).Call(ctx, "facts", nil, &out); err != nil {
		// Do not cache failures (e.g. plugin queried before host ready); a later
		// reconnect or claim can retry.
		return nativeFacts{}, false
	}
	cache.facts = out
	cache.ok = true
	return out, true
}
