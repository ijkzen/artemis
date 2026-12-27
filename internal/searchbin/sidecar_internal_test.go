package searchbin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func hexOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestDevPinsManifestMatchesVersionAndDigestShape(t *testing.T) {
	var m devPinManifest
	if err := json.Unmarshal(devPinsJSON, &m); err != nil {
		t.Fatalf("parse embedded dev-pins.json: %v", err)
	}
	if m.Version != Version {
		t.Fatalf("manifest version = %q, want package Version %q", m.Version, Version)
	}
	for _, plat := range []string{"darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64"} {
		e, ok := m.Platforms[plat]
		if !ok {
			t.Fatalf("manifest lacks platform %s", plat)
		}
		if len(e.TarSHA256) != 64 || len(e.BinarySHA256) != 64 {
			t.Fatalf("%s: digests must be 64 hex chars: %+v", plat, e)
		}
		if e.BinarySHA256 != strings.ToLower(e.BinarySHA256) || e.TarSHA256 != strings.ToLower(e.TarSHA256) {
			t.Fatalf("%s: digests must be lowercase hex", plat)
		}
		if !strings.HasSuffix(e.Asset, ".tar.gz") || !strings.Contains(e.Asset, Version) {
			t.Fatalf("%s: unexpected archive asset name %q", plat, e.Asset)
		}
		if devBinarySHA256[plat] != e.BinarySHA256 {
			t.Fatalf("%s: runtime digest map disagrees with manifest", plat)
		}
	}
}

func overridePlatformDigest(t *testing.T, sum string) {
	t.Helper()
	plat := runtime.GOOS + "-" + runtime.GOARCH
	prev, had := devBinarySHA256[plat]
	if sum == "" {
		delete(devBinarySHA256, plat)
	} else {
		devBinarySHA256[plat] = sum
	}
	t.Cleanup(func() {
		if had {
			devBinarySHA256[plat] = prev
		} else {
			delete(devBinarySHA256, plat)
		}
	})
}

func TestEnsureDaemonInInstallsVerifiedSidecar(t *testing.T) {
	content := "#!/bin/sh\nprintf 'sidecar-rg-ok\\n'\n"
	overridePlatformDigest(t, hexOf(content))

	exeDir := t.TempDir()
	sidecarFile := filepath.Join(exeDir, BinaryName(runtime.GOOS))
	if err := os.WriteFile(sidecarFile, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()

	binDir, err := EnsureDaemonIn(stateDir, exeDir)
	if err != nil {
		t.Fatalf("EnsureDaemonIn: %v", err)
	}
	if binDir != filepath.Join(stateDir, "bin") {
		t.Fatalf("binDir = %q, want %q", binDir, filepath.Join(stateDir, "bin"))
	}
	installed := filepath.Join(binDir, BinaryName(runtime.GOOS))
	got, err := os.ReadFile(installed)
	if err != nil || string(got) != content {
		t.Fatalf("installed bytes = %q err=%v, want %q", string(got), err, content)
	}
	link := filepath.Join(binDir, LinkName(runtime.GOOS))
	if runtime.GOOS == "windows" {
		// Windows installs rg.exe as a verified copy (unprivileged symlinks
		// are unavailable), so assert the link carries the verified bytes.
		linked, err := os.ReadFile(link)
		if err != nil || string(linked) != content {
			t.Fatalf("rg link bytes = %q err=%v, want the verified sidecar bytes %q", string(linked), err, content)
		}
	} else {
		resolved, err := filepath.EvalSymlinks(link)
		if err != nil {
			t.Fatalf("resolve rg link: %v", err)
		}
		if filepath.Base(resolved) != BinaryName(runtime.GOOS) {
			t.Fatalf("rg link resolves to %q, want %q", resolved, BinaryName(runtime.GOOS))
		}
		// Executing through the link works (POSIX shell script fixture).
		out, err := exec.Command(link).CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "sidecar-rg-ok" {
			t.Fatalf("executing installed rg link = %q err=%v", string(out), err)
		}
	}

	// Second call verifies and reuses the installed binary without error.
	if _, err := EnsureDaemonIn(stateDir, exeDir); err != nil {
		t.Fatalf("second EnsureDaemonIn: %v", err)
	}
}

func TestEnsureDaemonInRejectsTamperedSidecar(t *testing.T) {
	overridePlatformDigest(t, hexOf("good-bytes"))
	exeDir := t.TempDir()
	sidecarFile := filepath.Join(exeDir, BinaryName(runtime.GOOS))
	if err := os.WriteFile(sidecarFile, []byte("tampered-bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()

	_, err := EnsureDaemonIn(stateDir, exeDir)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error = %v, want ErrUnavailable on tampered sidecar", err)
	}
	link := filepath.Join(stateDir, "bin", LinkName(runtime.GOOS))
	if _, lerr := os.Stat(link); !errors.Is(lerr, os.ErrNotExist) {
		t.Fatalf("tampered sidecar left an rg link at %s", link)
	}
}

func TestEnsureDaemonInMissingOrUnpinnedSidecarIsUnavailable(t *testing.T) {
	emptyExe := t.TempDir()
	_, err := EnsureDaemonIn(t.TempDir(), emptyExe)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing sidecar error = %v, want ErrUnavailable", err)
	}

	overridePlatformDigest(t, "")
	if _, err := SidecarInstaller(emptyExe); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unpinned platform SidecarInstaller error = %v, want ErrUnavailable", err)
	}
}
