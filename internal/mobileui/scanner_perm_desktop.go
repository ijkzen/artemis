//go:build !ios && !android

package mobileui

import (
	"context"
	"errors"
)

// Non-phone targets never run the phone camera plugin's permission prompts:
// camera.New reports errors.ErrUnsupported there anyway, and desktop/macOS
// tests must never trigger a host AVFoundation permission dialog.
func platformCheckCameraPermission(context.Context) (cameraPermStatus, error) {
	return permUnsupported, nil
}

func platformRequestCameraPermission(context.Context) (cameraPermStatus, error) {
	return permUnsupported, nil
}

func platformOpenCameraSettings() error {
	return errors.ErrUnsupported
}
