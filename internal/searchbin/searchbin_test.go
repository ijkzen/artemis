package searchbin_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/fstest"

	"github.com/ijkzen/artemis/internal/searchbin"
)

// fakeInstaller returns an installer for the test platform with one asset.
func fakeInstaller(t *testing.T, content []byte) (searchbin.Installer, string) {
	t.Helper()
	asset := "rg-test"
	sum := sha256.Sum256(content)
	installer := searchbin.Installer{
		GOOS:   runtime.GOOS,
		GOARCH: runtime.GOARCH,
		Assets: fstest.MapFS{asset: {Data: content, Mode: 0o644}},
		Pins: map[string]searchbin.Pin{
			runtime.GOOS + "-" + runtime.GOARCH: {Asset: asset, SHA256: hex.EncodeToString(sum[:])},
		},
	}
	return installer, hex.EncodeToString(sum[:])
}

func TestInstallWritesPinnedBinaryAndLink(t *testing.T) {
	stateDir := t.TempDir()
	content := []byte("#!/bin/sh\necho pinned\n")
	installer, digest := fakeInstaller(t, content)

	binDir, err := installer.Install(stateDir)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if binDir != filepath.Join(stateDir, "bin") {
		t.Fatalf("bin dir = %q", binDir)
	}
	installed := filepath.Join(binDir, searchbin.BinaryName(runtime.GOOS))
	info, err := os.Stat(installed)
	if err != nil {
		t.Fatalf("stat pinned binary: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o755 {
		t.Fatalf("pinned binary mode = %v, want 0755", info.Mode().Perm())
	}

	link := filepath.Join(binDir, searchbin.LinkName(runtime.GOOS))
	if runtime.GOOS == "windows" {
		// Windows installs a copy because unprivileged symlinks are not
		// available.
		if _, err := os.Stat(link); err != nil {
			t.Fatalf("rg link: %v", err)
		}
	} else {
		resolved, err := filepath.EvalSymlinks(link)
		if err != nil {
			t.Fatalf("resolve rg link: %v", err)
		}
		if filepath.Base(resolved) != searchbin.BinaryName(runtime.GOOS) {
			t.Fatalf("rg resolves to %q, want the pinned %q", resolved, searchbin.BinaryName(runtime.GOOS))
		}
	}
	if got := filepath.Base(installed); got != searchbin.BinaryName(runtime.GOOS) {
		t.Fatalf("pinned file = %q", got)
	}
	if digest == "" {
		t.Fatal("empty digest")
	}
}

func TestEnsureReextractsTamperedBinary(t *testing.T) {
	stateDir := t.TempDir()
	content := []byte("#!/bin/sh\necho pinned\n")
	installer, _ := fakeInstaller(t, content)
	binDir, err := installer.Install(stateDir)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	installed := filepath.Join(binDir, searchbin.BinaryName(runtime.GOOS))
	if err := os.WriteFile(installed, []byte("#!/bin/sh\necho tampered\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := installer.Ensure(stateDir); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	data, err := os.ReadFile(installed)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(content) {
		t.Fatalf("Ensure did not restore the pinned bytes: %q", data)
	}
}

func TestInstallRejectsBadDigest(t *testing.T) {
	installer, _ := fakeInstaller(t, []byte("pinned"))
	installer.Pins[runtime.GOOS+"-"+runtime.GOARCH] = searchbin.Pin{
		Asset:  "rg-test",
		SHA256: "0000000000000000000000000000000000000000000000000000000000000000",
	}
	stateDir := t.TempDir()
	if _, err := installer.Install(stateDir); err == nil {
		t.Fatal("Install accepted a mismatched digest")
	}
	if _, err := os.Stat(filepath.Join(stateDir, "bin", searchbin.BinaryName(runtime.GOOS))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a failed install left a binary: %v", err)
	}
}

func TestInstallWithoutPinIsUnavailable(t *testing.T) {
	installer := searchbin.Installer{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	if _, err := installer.Install(t.TempDir()); !errors.Is(err, searchbin.ErrUnavailable) {
		t.Fatalf("Install error = %v, want ErrUnavailable", err)
	}
}

func TestDefaultHasNoDevelopmentAssets(t *testing.T) {
	if len(searchbin.Pins) > 0 {
		t.Skip("release build carries pinned assets")
	}
	// A development checkout has no release assets; the daemon must not fail
	// to start because of it.
	if _, err := searchbin.Default().Install(t.TempDir()); !errors.Is(err, searchbin.ErrUnavailable) {
		t.Fatalf("Default installer error = %v, want ErrUnavailable", err)
	}
}
