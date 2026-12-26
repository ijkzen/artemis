package apkinstall_test

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"github.com/ijkzen/artemis/internal/apkinstall"
)

func TestApkInstallUnsupportedOutsideAndroid(t *testing.T) {
	t.Parallel()
	// Invariant: on non-Android hosts (desktop tests, macOS dev runs) the
	// package never attempts a native plugin call and fails closed cleanly.
	if runtime.GOOS != "android" {
		if apkinstall.Supported() {
			t.Fatal("Supported() true outside Android")
		}
		if _, err := apkinstall.CanRequestInstalls(context.Background()); !errors.Is(err, apkinstall.ErrUnsupported) {
			t.Fatalf("CanRequestInstalls error = %v, want ErrUnsupported", err)
		}
		if err := apkinstall.Install(context.Background(), "/nonexistent.apk"); !errors.Is(err, apkinstall.ErrUnsupported) {
			t.Fatalf("Install error = %v, want ErrUnsupported", err)
		}
	}
}
