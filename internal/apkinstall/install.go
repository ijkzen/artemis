// Package apkinstall bridges the Android APK self-update flow to Android's
// system package installer through a MyGo native plugin. It never bypasses
// Android's install confirmation UI; calls to Install must run off the main
// goroutine (mygo.Native.Call requirement).
package apkinstall

import (
	"context"
	"errors"
	"fmt"
	"runtime"

	"github.com/egoist/mygo"
)

const pluginID = "artemis_apk_install"

var (
	// ErrIncompatibleAPK reports that the APK package name or signing
	// certificate differs from the currently installed Artemis app.
	ErrIncompatibleAPK = errors.New("apkinstall: APK package or signing certificate mismatch")
	// ErrUnsupported reports that the platform cannot self-install an APK.
	ErrUnsupported = errors.ErrUnsupported
)

// Status reports the Android "install unknown apps" permission state.
type Status struct {
	CanRequestInstalls bool `json:"canRequestInstalls"`
}

// Supported reports whether the native APK installer plugin is available
// in this build on Android.
func Supported() bool {
	return runtime.GOOS == "android" && mygo.Native(pluginID).Available()
}

// CanRequestInstalls reports whether Android currently lets this app request
// package installs (Settings > Apps > Special access > Install unknown apps).
func CanRequestInstalls(ctx context.Context) (bool, error) {
	if !Supported() {
		return false, ErrUnsupported
	}
	var s Status
	if err := mygo.Native(pluginID).Call(ctx, "status", nil, &s); err != nil {
		return false, err
	}
	return s.CanRequestInstalls, nil
}

// OpenInstallPermission opens the system settings page where the user grants
// this app permission to install unknown apps.
func OpenInstallPermission(ctx context.Context) error {
	if !Supported() {
		return ErrUnsupported
	}
	return mygo.Native(pluginID).Call(ctx, "openInstallPermission", nil, nil)
}

// Install verifies package name and signing certificate against the installed
// app and launches Android's system package installer for path. The user must
// confirm installation in the system UI. Call from a non-main goroutine.
func Install(ctx context.Context, path string) error {
	if !Supported() {
		return ErrUnsupported
	}
	var r struct {
		Launched bool `json:"launched"`
	}
	err := mygo.Native(pluginID).Call(ctx, "install", map[string]any{"path": path}, &r)
	if err != nil {
		var ne *mygo.NativeError
		if errors.As(err, &ne) {
			switch ne.Code {
			case "SignatureMismatch", "PackageMismatch":
				return fmt.Errorf("%w: %s", ErrIncompatibleAPK, ne.Message)
			}
		}
		return err
	}
	if !r.Launched {
		return errors.New("apkinstall: system installer was not launched")
	}
	return nil
}
