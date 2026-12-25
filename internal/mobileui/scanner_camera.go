package mobileui

import (
	"context"
	"errors"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/camera"
	"github.com/egoist/mygo/ui"
)

// defaultScannerBackend returns the production scanner backend backed by
// MyGo's official camera plugin and platform camera permission flow.
func defaultScannerBackend() scannerBackend {
	return realScannerBackend{}
}

type realScannerBackend struct{}

func (realScannerBackend) checkPermission(ctx context.Context) (cameraPermStatus, error) {
	return platformCheckCameraPermission(ctx)
}

func (realScannerBackend) requestPermission(ctx context.Context) (cameraPermStatus, error) {
	return platformRequestCameraPermission(ctx)
}

func (realScannerBackend) openSettings() error {
	return platformOpenCameraSettings()
}

func (realScannerBackend) startPreview(win *mygo.Window, onCode func(string)) (scannerSession, error) {
	if win == nil {
		return nil, errors.ErrUnsupported
	}
	cam, err := camera.New(win, camera.Options{
		Front: false,
		OnCode: func(code camera.Code) {
			onCode(code.Text)
		},
	})
	if err != nil {
		return nil, err
	}
	return &realScannerSession{cam: cam}, nil
}

// realScannerSession owns one camera preview and closes it exactly once.
type realScannerSession struct {
	cam  *camera.Camera
	once sync.Once
}

func (s *realScannerSession) previewSource() ui.NativeWebView {
	if s == nil || s.cam == nil {
		return nil
	}
	return s.cam
}

func (s *realScannerSession) close() {
	if s == nil {
		return
	}
	s.once.Do(func() {
		if s.cam != nil {
			s.cam.Destroy()
		}
	})
}
