package searchbin

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// devPinEntry pins one upstream release archive and the exact rg binary inside
// it. The tarball digest comes from upstream's published .sha256 file; the
// binary digest is computed from the verified extracted executable.
type devPinEntry struct {
	Asset        string `json:"asset"`
	TarSHA256    string `json:"tarSha256"`
	BinarySHA256 string `json:"binarySha256"`
}

type devPinManifest struct {
	Version   string                 `json:"version"`
	Platforms map[string]devPinEntry `json:"platforms"`
}

// dev-pins.json is the single manifest shared by Go (sidecar binary digest
// verification) and scripts/ripgrep_dev.py (download and tarball digest
// verification) so the two can never drift.
//
//go:embed dev-pins.json
var devPinsJSON []byte

var devBinarySHA256 = loadDevBinaryDigests()

func loadDevBinaryDigests() map[string]string {
	var m devPinManifest
	if err := json.Unmarshal(devPinsJSON, &m); err != nil || m.Version != Version {
		return map[string]string{}
	}
	out := make(map[string]string, len(m.Platforms))
	for plat, entry := range m.Platforms {
		out[plat] = entry.BinarySHA256
	}
	return out
}

// SidecarInstaller returns an Installer that stages the pinned ripgrep
// executable already placed beside a development server binary (at
// <exeDir>/<BinaryName>, e.g. rg-16.0.0) and verifies its pinned SHA-256
// before writing anything into SearchBinDir. Platforms without a pin in
// dev-pins.json report ErrUnavailable.
func SidecarInstaller(exeDir string) (Installer, error) {
	platform := runtime.GOOS + "-" + runtime.GOARCH
	sum := devBinarySHA256[platform]
	if sum == "" {
		return Installer{}, ErrUnavailable
	}
	if exeDir == "" {
		return Installer{}, fmt.Errorf("searchbin: sidecar executable directory is empty")
	}
	return Installer{
		GOOS:   runtime.GOOS,
		GOARCH: runtime.GOARCH,
		Assets: os.DirFS(exeDir),
		Pins: map[string]Pin{
			platform: {Asset: BinaryName(runtime.GOOS), SHA256: sum},
		},
	}, nil
}

// EnsureDaemon installs and verifies the search binary for a server daemon:
// release builds use the embedded pinned assets (Default); development builds
// without embedded pins fall back to the verified sidecar binary staged next
// to the daemon executable. Returns an ErrUnavailable-wrapping error when
// neither is present, and never links an unverified binary into SearchBinDir.
func EnsureDaemon(stateDir string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		binDir, derr := Default().Ensure(stateDir)
		if derr == nil {
			return binDir, nil
		}
		return "", err
	}
	exeDir := filepath.Dir(exe)
	if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exeDir = filepath.Dir(resolved)
	}
	return EnsureDaemonIn(stateDir, exeDir)
}

// EnsureDaemonIn is EnsureDaemon with an explicit daemon executable directory.
func EnsureDaemonIn(stateDir, exeDir string) (string, error) {
	binDir, err := Default().Ensure(stateDir)
	if err == nil {
		return binDir, nil
	}
	if !errors.Is(err, ErrUnavailable) {
		return "", err
	}
	sidecar, serr := SidecarInstaller(exeDir)
	if serr != nil {
		return "", err
	}
	binDir, serr = sidecar.Ensure(stateDir)
	if serr != nil {
		return "", fmt.Errorf("%w: sidecar install failed: %v", ErrUnavailable, serr)
	}
	return binDir, nil
}
