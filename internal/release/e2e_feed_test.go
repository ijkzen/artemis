package release_test

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/ijkzen/artemis/internal/release"
	"github.com/ijkzen/artemis/internal/update"
)

func TestSignedReleaseDirectoryServesAllClientsOverHTTP(t *testing.T) {
	t.Parallel()
	// Invariant (cross-package release -> HTTP -> clients): a release directory
	// built and signed by internal/release, served as a static mirror
	// directory, is fetched by update.Source.Check (Ed25519 manifest verify)
	// and every target artifact downloads and verifies with matching bytes —
	// including a corrupt manifest signature refusing every client.
	keyDir := filepath.Join(t.TempDir(), "keys")
	pubB64, privPath, err := release.EnsureKeyPair(keyDir)
	if err != nil {
		t.Fatal(err)
	}

	// Build a real single-root .app tar.gz plus raw Linux binaries and an APK.
	app := filepath.Join(t.TempDir(), "Artemis.app")
	if err := os.MkdirAll(filepath.Join(app, "Contents", "MacOS"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "Contents", "Info.plist"), []byte("<plist>v1.2.3</plist>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "Contents", "MacOS", "artemis"), []byte("darwin-client-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	dist := t.TempDir()
	darwinFile := "artemis-1.2.3-darwin-arm64.tar.gz"
	if err := release.WriteAppTarGz(app, filepath.Join(dist, darwinFile)); err != nil {
		t.Fatal(err)
	}
	rawTargets := map[string]string{
		"linux-amd64": "artemisd-1.2.3-linux-amd64",
		"linux-arm64": "artemisd-1.2.3-linux-arm64",
	}
	for _, f := range rawTargets {
		if err := os.WriteFile(filepath.Join(dist, f), []byte("server bytes of "+f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	apkTargets := map[string]string{
		update.TargetAndroidARM64:  "artemis-1.2.3-android-arm64-v8a.apk",
		update.TargetAndroidARM:    "artemis-1.2.3-android-armeabi-v7a.apk",
		update.TargetAndroidX86_64: "artemis-1.2.3-android-x86_64.apk",
	}
	for _, apkFile := range apkTargets {
		if err := os.WriteFile(filepath.Join(dist, apkFile), []byte("apk payload for "+apkFile), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	targets := map[string]string{
		"darwin-arm64": darwinFile,
		"linux-amd64":  rawTargets["linux-amd64"],
		"linux-arm64":  rawTargets["linux-arm64"],
	}
	for target, file := range apkTargets {
		targets[target] = file
	}
	if _, err := release.BuildManifest(release.ManifestOptions{
		Dir: dist, Version: "1.2.3", Tag: "v1.2.3", PrivKeyPath: privPath, Targets: targets,
	}); err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	if _, err := release.VerifyReleaseDir(dist, pubB64); err != nil {
		t.Fatalf("VerifyReleaseDir failed on freshly built dir: %v", err)
	}

	// Serve static mirror root (mirrors ARTEMIS_UPDATE_BASE_URL layout).
	var badSig atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if badSig.Load() && r.URL.Path == "/"+update.SignatureName {
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))))
			return
		}
		http.ServeFile(w, r, filepath.Join(dist, filepath.Base(r.URL.Path)))
	}))
	defer srv.Close()

	src := &update.Source{BaseURL: srv.URL, PublicKey: pubB64}
	m, err := src.Check(context.Background())
	if err != nil {
		t.Fatalf("client Check against release dir failed: %v", err)
	}

	cases := []struct{ target, kind string }{
		{update.TargetAndroidARM64, update.KindAndroidAPK},
		{update.TargetAndroidARM, update.KindAndroidAPK},
		{update.TargetAndroidX86_64, update.KindAndroidAPK},
		{"linux-amd64", update.KindLinuxServer},
		{"linux-arm64", update.KindLinuxServer},
		{"darwin-arm64", update.KindMacOSApp},
	}
	for _, tc := range cases {
		p, err := src.Download(context.Background(), m, tc.target, tc.kind, t.TempDir(), nil)
		if err != nil {
			t.Fatalf("Download %s failed: %v", tc.target, err)
		}
		a := m.ArtifactFor(tc.target, tc.kind)
		if a == nil || update.VerifyFile(p, a, pubB64) != nil {
			t.Fatalf("VerifyFile failed for %s", tc.target)
		}
	}

	// Refuse an invalid manifest signature on a fresh client check.
	badSig.Store(true)
	if _, err := src.Check(context.Background()); err == nil {
		t.Fatal("forged manifest signature accepted by client Check")
	}
}
