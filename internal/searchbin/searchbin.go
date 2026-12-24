// Package searchbin installs and verifies Artemis's bundled, pinned ripgrep.
//
// The release build embeds one ripgrep asset per target and pins its SHA-256.
// The first server start extracts it to <state-dir>/bin/rg-<version>, verifies
// the digest on every start, and links it as rg so the shell PATH resolves the
// pinned binary ahead of any host copy and glob/grep exec that link directly.
package searchbin

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
)

// Version is the pinned ripgrep release.
const Version = "16.0.0"

// ErrUnavailable reports that this build carries no asset for the platform.
// The server still starts; shell search simply has no bundled binary.
var ErrUnavailable = errors.New("searchbin: no bundled ripgrep asset for this platform")

// Pin is one platform's embedded asset and its expected digest.
type Pin struct {
	// Asset is the path inside the asset filesystem.
	Asset string
	// SHA256 is the lowercase hex digest of the asset bytes.
	SHA256 string
}

// Pins maps "<goos>-<goarch>" to the asset and digest. The release pipeline
// generates the entries; a development build has none.
var Pins = map[string]Pin{}

//go:embed assets
var embeddedAssets embed.FS

// Installer extracts and verifies one platform's asset.
type Installer struct {
	GOOS   string
	GOARCH string
	// Assets holds the pinned binary.
	Assets fs.FS
	// Pins is the digest manifest, keyed by "<goos>-<goarch>".
	Pins map[string]Pin
}

// Default returns the production installer.
func Default() Installer {
	return Installer{
		GOOS:   runtime.GOOS,
		GOARCH: runtime.GOARCH,
		Assets: embeddedAssets,
		Pins:   Pins,
	}
}

// BinaryName is the versioned installed file name, rg-16.0.0[.exe].
func BinaryName(goos string) string {
	name := "rg-" + Version
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// LinkName is the unversioned name PATH resolution uses, rg[.exe].
func LinkName(goos string) string {
	if goos == "windows" {
		return "rg.exe"
	}
	return "rg"
}

// BinDir is the directory the installer manages.
func BinDir(stateDir string) string {
	return filepath.Join(stateDir, "bin")
}

// Ensure verifies the installed binary and re-extracts it when it is missing
// or has changed. It returns the PATH directory.
func (i Installer) Ensure(stateDir string) (string, error) {
	binDir := BinDir(stateDir)
	if err := i.verify(binDir); err == nil {
		if err := i.link(binDir); err != nil {
			return "", err
		}
		return binDir, nil
	}
	return i.Install(stateDir)
}

// Install writes and verifies the pinned binary and its rg link.
func (i Installer) Install(stateDir string) (string, error) {
	pin, ok := i.Pins[i.platform()]
	if !ok || pin.Asset == "" || pin.SHA256 == "" {
		return "", ErrUnavailable
	}
	if i.Assets == nil || !fs.ValidPath(pin.Asset) || !filepath.IsLocal(filepath.FromSlash(pin.Asset)) {
		return "", fmt.Errorf("searchbin: invalid asset name %q", pin.Asset)
	}
	data, err := fs.ReadFile(i.Assets, pin.Asset)
	if err != nil {
		return "", fmt.Errorf("searchbin: read asset: %w", err)
	}
	digest := digestOf(data)
	if digest != pin.SHA256 {
		return "", fmt.Errorf("searchbin: asset %s digest %s, want %s", pin.Asset, digest, pin.SHA256)
	}

	binDir := BinDir(stateDir)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return "", fmt.Errorf("searchbin: create bin directory: %w", err)
	}
	target := filepath.Join(binDir, BinaryName(i.GOOS))
	if err := writeAtomic(target, data, 0o755); err != nil {
		return "", err
	}
	if err := i.link(binDir); err != nil {
		return "", err
	}
	if err := i.verify(binDir); err != nil {
		return "", err
	}
	return binDir, nil
}

// verify checks the installed binary against the pin.
func (i Installer) verify(binDir string) error {
	pin, ok := i.Pins[i.platform()]
	if !ok || pin.SHA256 == "" {
		return ErrUnavailable
	}
	file, err := os.Open(filepath.Join(binDir, BinaryName(i.GOOS)))
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return err
	}
	got := hex.EncodeToString(hasher.Sum(nil))
	if got != pin.SHA256 {
		return fmt.Errorf("searchbin: installed ripgrep digest %s, want %s", got, pin.SHA256)
	}
	return nil
}

// link points rg at the versioned binary. Unix uses a relative symlink;
// Windows copies the file because unprivileged symlinks are unavailable.
func (i Installer) link(binDir string) error {
	target := BinaryName(i.GOOS)
	link := filepath.Join(binDir, LinkName(i.GOOS))
	if i.GOOS == "windows" {
		data, err := os.ReadFile(filepath.Join(binDir, target))
		if err != nil {
			return err
		}
		return writeAtomic(link, data, 0o755)
	}
	temp := link + ".tmp-" + strconv.Itoa(os.Getpid())
	_ = os.Remove(temp)
	if err := os.Symlink(target, temp); err != nil {
		return fmt.Errorf("searchbin: link rg: %w", err)
	}
	if err := os.Rename(temp, link); err != nil {
		_ = os.Remove(temp)
		return fmt.Errorf("searchbin: replace rg link: %w", err)
	}
	return nil
}

// platform is the manifest key for this installer.
func (i Installer) platform() string {
	goos, goarch := i.GOOS, i.GOARCH
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	return goos + "-" + goarch
}

// writeAtomic replaces path with data at mode, never leaving a partial file.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".artemis-rg-*")
	if err != nil {
		return fmt.Errorf("searchbin: create temp: %w", err)
	}
	tempName := temp.Name()
	cleanup := func() {
		_ = temp.Close()
		_ = os.Remove(tempName)
	}
	if err := temp.Chmod(mode); err != nil {
		cleanup()
		return fmt.Errorf("searchbin: chmod temp: %w", err)
	}
	if _, err := temp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("searchbin: write temp: %w", err)
	}
	if err := temp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("searchbin: sync temp: %w", err)
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(tempName)
		return fmt.Errorf("searchbin: close temp: %w", err)
	}
	if runtime.GOOS == "windows" {
		// Windows rename does not replace an existing file.
		_ = os.Remove(path)
	}
	if err := os.Rename(tempName, path); err != nil {
		_ = os.Remove(tempName)
		return fmt.Errorf("searchbin: install %s: %w", filepath.Base(path), err)
	}
	return nil
}

// digestOf returns the lowercase hex SHA-256 of data.
func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
