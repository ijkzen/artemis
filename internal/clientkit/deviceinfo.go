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
	Model      string
	AppVersion string
	ClientKind string
}

// LocalDeviceInfo collects this process's device facts from public OS
// interfaces. The caller names the client kind; model and platform version
// are best effort and stay empty when the platform does not report them.
func LocalDeviceInfo(clientKind string) DeviceInfo {
	hostname, _ := os.Hostname()
	return DeviceInfo{
		Os:         runtime.GOOS,
		OsVersion:  platformOSVersion(),
		Arch:       runtime.GOARCH,
		Hostname:   hostname,
		Model:      platformModel(),
		AppVersion: version.Version,
		ClientKind: clientKind,
	}
}

// autoDeviceNameLimit mirrors the server's default 64-rune device-name cap so
// an auto-derived model or hostname never makes a claim fail with name_too_long.
const autoDeviceNameLimit = 64

// deviceNameOf is the compatibility name stored at claim time: the model, then
// a real hostname (never Android's bare "localhost"), then the platform name.
// The client list's live title uses metadata.Model and metadata.Hostname too,
// so upgraded existing rows refresh without rewriting this stored name.
func deviceNameOf(info DeviceInfo) string {
	if model := cleanHardwareModel(info.Model); model != "" {
		return capDeviceNameRunes(model)
	}
	switch strings.ToLower(strings.TrimSpace(info.Hostname)) {
	case "", "localhost":
	default:
		return capDeviceNameRunes(strings.TrimSpace(info.Hostname))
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

func capDeviceNameRunes(value string) string {
	runes := []rune(strings.TrimSpace(value))
	if len(runes) > autoDeviceNameLimit {
		runes = runes[:autoDeviceNameLimit]
	}
	return strings.TrimSpace(string(runes))
}

// cleanHardwareModel filters OEM placeholder strings (common on DIY PCs and
// virtual boards) to empty so callers fall through to hostname / OS name.
func cleanHardwareModel(value string) string {
	value = strings.TrimSpace(value)
	switch strings.ToLower(value) {
	case "", "to be filled by o.e.m.", "to be filled by o.e.m", "default string",
		"system product name", "product name not specified", "not specified",
		"none", "unknown", "n/a", "na":
		return ""
	}
	return value
}

// wire renders the facts for the claim and update requests.
func (info DeviceInfo) wire() protocol.DeviceMetadata {
	return protocol.DeviceMetadata{
		Os:         protocol.NewOptString(info.Os),
		OsVersion:  protocol.NewOptString(info.OsVersion),
		Arch:       protocol.NewOptString(info.Arch),
		Hostname:   protocol.NewOptString(info.Hostname),
		Model:      protocol.NewOptString(info.Model),
		AppVersion: protocol.NewOptString(info.AppVersion),
		ClientKind: protocol.NewOptDeviceMetadataClientKind(protocol.DeviceMetadataClientKind(info.ClientKind)),
	}
}
