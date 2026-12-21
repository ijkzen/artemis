package clientkit

import (
	"os"
	"runtime"
	"strings"

	"github.com/ijkzen/artemis/internal/version"
	"github.com/ijkzen/artemis/protocol"
)

// ClientKind names the kind of client that reports its device info.
const (
	KindDesktop = "desktop"
	KindMobile  = "mobile"
	KindSDK     = "sdk"
)

// DeviceInfo is what a client reports about itself: once when it claims a
// pairing, and refreshed on every reconnect. The facts are display-only —
// the server stores them trimmed and length-capped, and they never carry
// authority. The zero value reports nothing.
type DeviceInfo struct {
	Os         string
	OsVersion  string
	Arch       string
	Hostname   string
	AppVersion string
	ClientKind string
}

// LocalDeviceInfo collects this process's device facts. The caller names the
// client kind; the platform version is best effort and stays empty when the
// platform does not report one.
func LocalDeviceInfo(clientKind string) DeviceInfo {
	hostname, _ := os.Hostname()
	return DeviceInfo{
		Os:         runtime.GOOS,
		OsVersion:  platformOSVersion(),
		Arch:       runtime.GOARCH,
		Hostname:   hostname,
		AppVersion: version.Version,
		ClientKind: clientKind,
	}
}

// deviceNameOf is the name a claim carries by default: the device's own
// hostname, or the platform's name when the hostname is empty or the bare
// "localhost" Android reports — a name no two devices could tell apart.
// The hostname itself keeps riding the metadata, so the device list's
// platform line stays honest.
func deviceNameOf(info DeviceInfo) string {
	switch strings.ToLower(strings.TrimSpace(info.Hostname)) {
	case "", "localhost":
	default:
		return strings.TrimSpace(info.Hostname)
	}
	switch info.Os {
	case "android":
		return "Android"
	case "ios":
		return "iPhone"
	case "darwin":
		return "Mac"
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	}
	return ""
}

// wire renders the facts for the claim and update requests.
func (info DeviceInfo) wire() protocol.DeviceMetadata {
	return protocol.DeviceMetadata{
		Os:         protocol.NewOptString(info.Os),
		OsVersion:  protocol.NewOptString(info.OsVersion),
		Arch:       protocol.NewOptString(info.Arch),
		Hostname:   protocol.NewOptString(info.Hostname),
		AppVersion: protocol.NewOptString(info.AppVersion),
		ClientKind: protocol.NewOptDeviceMetadataClientKind(protocol.DeviceMetadataClientKind(info.ClientKind)),
	}
}
