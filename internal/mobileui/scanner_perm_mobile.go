//go:build ios || android

package mobileui

import (
	"context"

	"github.com/egoist/mygo/plugins/permissionflow"
)

// Phone camera permissions go through permissionflow so a denied user is told
// what is missing and sent to system settings instead of staring at the blank
// preview that plugins/camera leaves when its internal request is refused.
func platformCheckCameraPermission(context.Context) (cameraPermStatus, error) {
	st, err := permissionflow.Check(permissionflow.Camera)
	return mapPermissionflowStatus(st), err
}

func platformRequestCameraPermission(ctx context.Context) (cameraPermStatus, error) {
	st, err := permissionflow.Request(ctx, permissionflow.Camera)
	return mapPermissionflowStatus(st), err
}

func platformOpenCameraSettings() error {
	return permissionflow.OpenSettings(permissionflow.Camera)
}

func mapPermissionflowStatus(st permissionflow.Status) cameraPermStatus {
	switch st {
	case permissionflow.Granted:
		return permGranted
	case permissionflow.NotDetermined:
		return permNotDetermined
	case permissionflow.Denied:
		return permDenied
	default:
		return permUnknown
	}
}
