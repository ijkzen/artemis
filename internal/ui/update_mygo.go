package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/egoist/mygo"

	"github.com/ijkzen/artemis/internal/update"
	"github.com/ijkzen/artemis/internal/version"
)

// mygoDesktopUpdateSource adapts the verified artemis-release.json to MyGo's
// per-target UpdateSource. The synthesized manifest is produced in memory
// only and never published (ADR-0005); MyGo then verifies the archive size
// and the Ed25519 raw-SHA-256 signature itself before staging the swap.
type mygoDesktopUpdateSource struct {
	src *update.Source
}

func (s mygoDesktopUpdateSource) Manifest(ctx context.Context, _ bool) (io.ReadCloser, error) {
	m, err := s.src.Check(ctx)
	if err != nil {
		return nil, err
	}
	target := "darwin-" + runtime.GOARCH
	a := m.ArtifactFor(target, update.KindMacOSApp)
	if a == nil {
		return nil, fmt.Errorf("release %s has no macOS app artifact for %s", m.Version, target)
	}
	manifest := struct {
		Version   string `json:"version"`
		Notes     string `json:"notes,omitempty"`
		Date      string `json:"date,omitempty"`
		URL       string `json:"url"`
		Size      int64  `json:"size"`
		Signature string `json:"signature"`
	}{
		Version:   m.Version,
		Notes:     m.Notes,
		Date:      m.Date,
		URL:       s.src.AssetURLFor(m, a),
		Size:      a.Size,
		Signature: a.Signature,
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (s mygoDesktopUpdateSource) Open(ctx context.Context, url string) (io.ReadCloser, error) {
	return s.src.Open(ctx, url)
}

// mygoDesktopUpdateBackend is the production backend over mygo.Updater.
type mygoDesktopUpdateBackend struct{}

func newMygoDesktopUpdateBackend() desktopUpdateBackend {
	// Check compares the feed version against App.Version(); make sure it is
	// the exact build version (including prerelease) rather than only the
	// x.y.z CFBundleShortVersionString core.
	mygo.App.SetVersion(version.Version)
	src := &update.Source{UserAgent: "artemis-desktop/" + update.NormalizeVersion(version.Version)}
	if base := strings.TrimSpace(os.Getenv("ARTEMIS_UPDATE_BASE_URL")); base != "" {
		src.BaseURL = base
	}
	mygo.Updater.SetSource(mygoDesktopUpdateSource{src: src})
	return &mygoDesktopUpdateBackend{}
}

func (b *mygoDesktopUpdateBackend) Enabled() bool { return mygo.Updater.Enabled() }

func (b *mygoDesktopUpdateBackend) Check(ctx context.Context) (desktopUpdateHandle, error) {
	up, err := mygo.Updater.Check(ctx)
	if err != nil {
		return nil, err
	}
	if up == nil {
		return nil, nil
	}
	return &mygoDesktopUpdateHandle{up: up}, nil
}

func (b *mygoDesktopUpdateBackend) Relaunch() { mygo.App.Relaunch() }

type mygoDesktopUpdateHandle struct {
	up *mygo.Update
}

func (h *mygoDesktopUpdateHandle) Version() string { return h.up.Version }
func (h *mygoDesktopUpdateHandle) Notes() string   { return h.up.Notes }
func (h *mygoDesktopUpdateHandle) Stage(ctx context.Context, progress func(received, total int64)) error {
	if h.up == nil {
		return errors.New("nil update handle")
	}
	return h.up.Install(ctx, progress)
}

func openReleasesPage() error {
	return mygo.Shell.OpenExternal(updatesReleasePageURL)
}
