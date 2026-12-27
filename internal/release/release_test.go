package release_test

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/release"
	"github.com/ijkzen/artemis/internal/update"
)

func TestEnsureKeyPairStable0600AndRejectsMismatchedPubFile(t *testing.T) {
	t.Parallel()
	// Invariant: key generation is idempotent, private key is 0600, derived
	// public matches .pub, and a stale/mismatched .pub aborts instead of mixing
	// keys across releases.
	dir := filepath.Join(t.TempDir(), "keys")
	pub1, privPath, err := release.EnsureKeyPair(dir)
	if err != nil {
		t.Fatalf("EnsureKeyPair: %v", err)
	}
	if st, _ := os.Stat(privPath); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("private key mode = %v, want 0600", st.Mode().Perm())
	}
	derived, err := release.PublicKeyFromPrivateFile(privPath)
	if err != nil || derived != pub1 {
		t.Fatalf("derived pub mismatch: %s vs %s err=%v", derived, pub1, err)
	}
	pub2, _, err := release.EnsureKeyPair(dir)
	if err != nil || pub2 != pub1 {
		t.Fatalf("EnsureKeyPair rotated existing key: %s -> %s err=%v", pub1, pub2, err)
	}
	if err := os.WriteFile(filepath.Join(dir, release.PublicKeyName), []byte("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := release.EnsureKeyPair(dir); err == nil {
		t.Fatal("mismatched .pub file silently accepted")
	}
}

func TestWriteAppTarGzAndVerifySingleRootBundle(t *testing.T) {
	t.Parallel()
	// Invariant: packed .app archives have one top-level Artemis.app/ root,
	// preserve executable permissions and symlinks, and contain no absolute
	// or traversal paths (MyGo stageBundle requires a single .app root).
	base := t.TempDir()
	app := filepath.Join(base, "Artemis.app")
	for _, sub := range []string{"Contents/MacOS", "Contents/Resources"} {
		if err := os.MkdirAll(filepath.Join(app, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(app, "Contents", "Info.plist"), []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "Contents", "MacOS", "artemis"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "Contents", "Resources", "artemisd"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../MacOS/artemis", filepath.Join(app, "Contents", "Resources", "link-artemis")); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(base, "Artemis-1.0.0-darwin-arm64.tar.gz")
	if err := release.WriteAppTarGz(app, out); err != nil {
		t.Fatalf("WriteAppTarGz: %v", err)
	}
	if err := release.VerifyAppTarGz(out); err != nil {
		t.Fatalf("VerifyAppTarGz: %v", err)
	}

	// Inspect tar entries directly to prove root name, mode and symlink type.
	f, _ := os.Open(out)
	defer func() { _ = f.Close() }()
	gz, _ := gzip.NewReader(f)
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	sawExecMode, sawSymlink := false, false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(h.Name, "Artemis.app/") && h.Name != "Artemis.app" {
			t.Fatalf("entry outside Artemis.app root: %s", h.Name)
		}
		if strings.Contains(h.Name, "..") {
			t.Fatalf("traversal entry: %s", h.Name)
		}
		if h.Name == "Artemis.app/Contents/MacOS/artemis" && h.Mode&0o111 != 0 {
			sawExecMode = true
		}
		if h.Typeflag == tar.TypeSymlink && strings.ReplaceAll(h.Linkname, `\`, "/") == "../MacOS/artemis" {
			sawSymlink = true
		}
	}
	if !sawExecMode || !sawSymlink {
		t.Fatalf("mode or symlink lost: exec=%v symlink=%v", sawExecMode, sawSymlink)
	}
}

func TestBuildAndVerifyReleaseDirCatchesTamperingAndKeyMismatch(t *testing.T) {
	t.Parallel()
	// Invariant: VerifyReleaseDir accepts a freshly built release directory
	// against its signing public key, and rejects on-disk artifact tampering
	// and verification with a different public key before upload.
	base := t.TempDir()
	keyDir := filepath.Join(base, "keys")
	pubB64, privPath, err := release.EnsureKeyPair(keyDir)
	if err != nil {
		t.Fatal(err)
	}
	distDir := filepath.Join(base, "dist")
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		update.TargetLinuxAMD64:   "artemisd-1.2.0-linux-amd64",
		update.TargetAndroidARM64: "artemis-1.2.0-android-arm64-v8a.apk",
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(distDir, f), []byte("payload for "+f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := release.BuildManifest(release.ManifestOptions{
		Dir: distDir, Version: "1.2.0", Tag: "v1.2.0", PrivKeyPath: privPath, Targets: files,
	}); err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	if _, err := release.VerifyReleaseDir(distDir, pubB64); err != nil {
		t.Fatalf("VerifyReleaseDir on fresh build failed: %v", err)
	}

	// Different public key must fail manifest signature verification.
	otherDir := filepath.Join(base, "otherkeys")
	otherPub, _, err := release.EnsureKeyPair(otherDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := release.VerifyReleaseDir(distDir, otherPub); err == nil {
		t.Fatal("wrong embedded public key accepted")
	}

	// Tampering with an artifact byte must fail size/hash/signature checks.
	target := filepath.Join(distDir, files[update.TargetAndroidARM64])
	if err := os.WriteFile(target, []byte("payload for tampered apk bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := release.VerifyReleaseDir(distDir, pubB64); err == nil {
		t.Fatal("tampered artifact on disk still verified")
	}
}
