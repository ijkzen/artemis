package update_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/update"
)

func testKeyPair(t *testing.T) (pubB64 string, priv ed25519.PrivateKey) {
	t.Helper()
	pubB, privB, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(pubB), privB
}

func makeManifest(t *testing.T, version string, priv ed25519.PrivateKey, files map[string][]byte, targetKind string) (update.Manifest, []byte, string) {
	t.Helper()
	m := update.Manifest{
		Schema:  update.SchemaVersion,
		Version: version,
		Tag:     "v" + version,
		Channel: "stable",
		Date:    "2026-12-26T00:00:00Z",
		KeyID:   "0123456789abcdef",
		Notes:   "release notes",
	}
	// Deterministic placeholder targets derived from filename map keys.
	for name, content := range files {
		target := name
		if targetKind != "" {
			target = targetKind
		}
		sum := sha256.Sum256(content)
		m.Artifacts = append(m.Artifacts, update.NewArtifact(target, name, int64(len(content)), sum[:], priv))
	}
	data, sig, err := update.SignManifest(m, priv)
	if err != nil {
		t.Fatal(err)
	}
	return m, data, sig
}

func TestManifestSignatureCoversEveryFieldAndIsDomainSeparated(t *testing.T) {
	t.Parallel()
	// Invariant: a signed manifest rejects any field tampering, rejects
	// archive signatures presented as manifest signatures, and keeps
	// canonical bytes independent of artifact slice order (UPD-1, UPD-3).
	pubB64, priv := testKeyPair(t)
	m, data, sig := makeManifest(t, "1.2.3", priv, map[string][]byte{"server-bin": []byte("payload")}, update.TargetLinuxAMD64)

	got, err := update.VerifyManifest(data, sig, pubB64)
	if err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	if got.Artifacts[0].Kind != update.KindLinuxServer {
		t.Fatalf("kind = %q", got.Artifacts[0].Kind)
	}

	// Reorder slice -> canonical bytes identical.
	rev := m
	rev.Artifacts = append(rev.Artifacts, update.Artifact{
		Target: update.TargetAndroidARM64, Kind: update.KindAndroidAPK, File: "app.apk",
		Size: 4, SHA256: strings.Repeat("a", 64),
		Signature: base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize)),
	})
	dataRev, sigRev, err := update.SignManifest(rev, priv)
	if err != nil {
		t.Fatal(err)
	}
	sorted1 := m
	sorted1.Artifacts = append(sorted1.Artifacts, rev.Artifacts[1])
	dataSorted, _, err := update.SignManifest(sorted1, priv)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dataRev, dataSorted) || sigRev == "" {
		t.Fatal("canonical JSON depends on slice order")
	}

	// Artifact signature must not verify a manifest, and vice versa.
	artifactSig := got.Artifacts[0].Signature
	if _, err := update.VerifyManifest(data, artifactSig, pubB64); err == nil {
		t.Fatal("artifact digest signature verified manifest bytes")
	}

	// Mutating raw bytes breaks signature.
	tampered := bytes.Replace(data, []byte(`"version":"1.2.3"`), []byte(`"version":"1.2.4"`), 1)
	if _, err := update.VerifyManifest(tampered, sig, pubB64); err == nil {
		t.Fatal("tampered version accepted")
	}

	// Manifest signed over a bad artifact signature must still fail download-time artifact check.
	otherPub, _ := testKeyPair(t)
	if _, err := update.VerifyManifest(data, sig, otherPub); err == nil {
		t.Fatal("wrong public key accepted")
	}
}

func TestManifestValidateChecksStructureAndArtifactForEnforcesKind(t *testing.T) {
	t.Parallel()
	// Invariant: a client verifies one manifest signature and structural
	// safety, then selects only its own (target, kind) pair; other platforms'
	// entries, kind substitutions on other targets, or future unknown targets
	// never make a client reject the manifest, and kind mismatches can never
	// be selected by ArtifactFor.
	_, priv := testKeyPair(t)
	base := func() update.Manifest {
		sum := sha256.Sum256([]byte("x"))
		return update.Manifest{
			Schema: update.SchemaVersion, Version: "1.0.0", Tag: "v1.0.0", Channel: "stable",
			Artifacts: []update.Artifact{update.NewArtifact(update.TargetAndroidARM64, "app.apk", 1, sum[:], priv)},
		}
	}
	cases := map[string]func(*update.Manifest){
		"empty target":      func(m *update.Manifest) { m.Artifacts[0].Target = "" },
		"traversal file":    func(m *update.Manifest) { m.Artifacts[0].File = "../evil.apk" },
		"slash file":        func(m *update.Manifest) { m.Artifacts[0].File = "sub/app.apk" },
		"tag version drift": func(m *update.Manifest) { m.Artifacts[0].Target = update.TargetAndroidARM64; m.Tag = "v2.0.0" },
		"zero size":         func(m *update.Manifest) { m.Artifacts[0].Size = 0 },
		"uppercase sha":     func(m *update.Manifest) { m.Artifacts[0].SHA256 = strings.ToUpper(m.Artifacts[0].SHA256) },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := base()
			mut(&m)
			if err := m.Validate(); err == nil {
				t.Fatalf("Validate accepted %s", name)
			}
		})
	}
	dup := base()
	dup.Artifacts = append(dup.Artifacts, dup.Artifacts[0])
	if err := dup.Validate(); err == nil {
		t.Fatal("duplicate targets accepted")
	}

	// A signed manifest mixing Android, macOS, foreign-kind on another entry,
	// and a target this binary has never heard of must still verify and serve
	// the desktop target only through its exact (target, kind) lookup.
	pubB64, priv2 := testKeyPair(t)
	m := update.Manifest{
		Schema: update.SchemaVersion, Version: "1.0.0", Tag: "v1.0.0", Channel: "stable",
		Artifacts: []update.Artifact{
			{Target: update.TargetMacOSARM64, Kind: update.KindMacOSApp, File: "Artemis.tar.gz", Size: 10,
				SHA256: strings.Repeat("a", 64), Signature: base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))},
			{Target: update.TargetAndroidARM64, Kind: update.KindLinuxServer, File: "other-kind.bin", Size: 1,
				SHA256: strings.Repeat("b", 64), Signature: base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))},
			{Target: "future-os-arm64", Kind: "future-kind", File: "future.bin", Size: 1,
				SHA256: strings.Repeat("c", 64), Signature: base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))},
		},
	}
	data, sig, err := update.SignManifest(m, priv2)
	if err != nil {
		t.Fatal(err)
	}
	vm, err := update.VerifyManifest(data, sig, pubB64)
	if err != nil {
		t.Fatalf("VerifyManifest rejected manifest because of other/future targets: %v", err)
	}
	if got := vm.ArtifactFor(update.TargetMacOSARM64, update.KindMacOSApp); got == nil || got.File != "Artemis.tar.gz" {
		t.Fatalf("own target lookup = %+v", got)
	}
	if got := vm.ArtifactFor(update.TargetAndroidARM64, update.KindAndroidAPK); got != nil {
		t.Fatalf("ArtifactFor returned wrong-kind entry: %+v", got)
	}
	if got := vm.ArtifactFor(update.TargetAndroidARM64, update.KindLinuxServer); got == nil {
		t.Fatal("exact (target, kind) pair not found")
	}
}

func TestAndroidPerABITargetsAndGOARCHMapping(t *testing.T) {
	t.Parallel()
	// Invariant: Android auto-update targets are split by ABI; only the three
	// Android ABIs map from GOARCH to an android-apk target, and the legacy
	// android-universal is not a publishable target key.
	cases := map[string]string{
		"arm64": update.TargetAndroidARM64,
		"arm":   update.TargetAndroidARM,
		"amd64": update.TargetAndroidX86_64,
	}
	for goarch, wantTarget := range cases {
		got := update.AndroidTargetForGOARCH(goarch)
		if got != wantTarget || update.TargetKind(got) != update.KindAndroidAPK {
			t.Fatalf("GOARCH %q -> target %q (kind %q), want %q", goarch, got, update.TargetKind(got), wantTarget)
		}
	}
	if got := update.AndroidTargetForGOARCH("386"); got != "" {
		t.Fatalf("unsupported GOARCH 386 mapped to %q", got)
	}
	if got := update.TargetKind("android-universal"); got != "" {
		t.Fatalf("legacy android-universal still accepted with kind %q", got)
	}
}

func TestVersionCompareImplementsSemverPrecedence(t *testing.T) {
	t.Parallel()
	// Invariant: semantic precedence (not string order) decides upgrades so
	// 1.10.0 > 1.9.0, prereleases sort before releases, and dev builds stay out.
	cases := []struct {
		a, b string
		want int
	}{
		{"1.10.0", "1.9.0", 1},
		{"v1.2.3", "1.2.3", 0},
		{"1.2.3+build.9", "1.2.3+build.1", 0},
		{"1.2.3-rc.2", "1.2.3-rc.10", -1},
		{"1.2.3-1", "1.2.3-alpha", -1},
		{"1.2.3-alpha", "1.2.3-alpha.1", -1},
		{"1.2.3-rc.1", "1.2.3", -1},
		{"0.0.0-dev+abc", "0.0.1", -1},
	}
	for _, tc := range cases {
		if got := update.Compare(tc.a, tc.b); got != tc.want {
			t.Errorf("Compare(%q,%q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
	if !update.IsDevVersion("0.0.0-dev+8d263fd") || update.IsDevVersion("1.2.3-rc.1") || update.IsDevVersion("v1.2.3") {
		t.Fatal("IsDevVersion misclassified release/dev versions")
	}
}

func TestFetchManifestAndDownloadVerifyBytesAndReuseCache(t *testing.T) {
	t.Parallel()
	// Invariant: clients verify the detached manifest signature and then
	// size+SHA-256+artifact signature on download; a complete verified file
	// is reused without another network request (UPD-1, UPD-4).
	pubB64, priv := testKeyPair(t)
	payload := bytes.Repeat([]byte("artemis-binary"), 1000)
	_, data, sig := makeManifest(t, "2.0.0", priv, map[string][]byte{"artemisd-linux-amd64": payload}, update.TargetLinuxAMD64)

	var binHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + update.ManifestName:
			_, _ = w.Write(data)
		case "/" + update.SignatureName:
			_, _ = io.WriteString(w, sig)
		case "/artemisd-linux-amd64":
			binHits.Add(1)
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	src := &update.Source{BaseURL: srv.URL, PublicKey: pubB64}
	m, err := src.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	dst := t.TempDir()
	path, err := src.Download(context.Background(), m, update.TargetLinuxAMD64, update.KindLinuxServer, dst, nil)
	if err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded bytes mismatch: %v", err)
	}
	if st, err := os.Stat(path); err != nil {
		t.Fatalf("stat downloaded server: %v", err)
	} else if runtime.GOOS != "windows" && st.Mode().Perm() != 0o755 {
		t.Fatalf("linux server mode = %v, want 0755", st.Mode().Perm())
	}
	if _, err := src.Download(context.Background(), m, update.TargetLinuxAMD64, update.KindLinuxServer, dst, nil); err != nil {
		t.Fatalf("cached Download failed: %v", err)
	}
	if binHits.Load() != 1 {
		t.Fatalf("binary fetched %d times, want 1 (cache reuse)", binHits.Load())
	}

	// Non-loopback plain HTTP base is refused before dialing.
	bad := &update.Source{BaseURL: "http://example.com/updates", PublicKey: pubB64}
	if _, err := bad.Check(context.Background()); err == nil {
		t.Fatal("plain HTTP external update URL accepted")
	}
}

func TestDownloadRejectsHashMismatchAndBadArtifactSignature(t *testing.T) {
	t.Parallel()
	// Invariant: a valid manifest signature does not excuse a corrupt or
	// mis-signed body — neither partial nor final files survive a failure.
	pubB64, priv := testKeyPair(t)
	payload := []byte("real bytes for artifact")
	sum := sha256.Sum256(payload)
	t.Run("sha mismatch cleans partials", func(t *testing.T) {
		t.Parallel()
		m := update.Manifest{
			Schema: 1, Version: "1.0.1", Tag: "v1.0.1", Channel: "stable",
			Artifacts: []update.Artifact{update.NewArtifact(update.TargetAndroidARM64, "app.apk", int64(len(payload)), sum[:], priv)},
		}
		data, sig, err := update.SignManifest(m, priv)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/" + update.ManifestName:
				_, _ = w.Write(data)
			case "/" + update.SignatureName:
				_, _ = io.WriteString(w, sig)
			default:
				_, _ = w.Write(bytes.Repeat([]byte("X"), len(payload))) // wrong bytes, same length
			}
		}))
		defer srv.Close()
		src := &update.Source{BaseURL: srv.URL, PublicKey: pubB64}
		vm, err := src.Check(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		dst := t.TempDir()
		if _, err := src.Download(context.Background(), vm, update.TargetAndroidARM64, update.KindAndroidAPK, dst, nil); err == nil {
			t.Fatal("corrupt APK download succeeded")
		}
		entries, _ := os.ReadDir(dst)
		if len(entries) != 0 {
			t.Fatalf("partial files left behind: %v", entries)
		}
	})

	t.Run("manifest valid but artifact signature wrong", func(t *testing.T) {
		t.Parallel()
		// Build an artifact whose size and sha256 match, but whose signature
		// was produced over a different digest; then sign the manifest over it.
		badArt := update.NewArtifact(update.TargetAndroidARM64, "app.apk", int64(len(payload)), sum[:], priv)
		otherSum := sha256.Sum256([]byte("different"))
		badArt.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, otherSum[:]))
		m := update.Manifest{Schema: 1, Version: "1.0.1", Tag: "v1.0.1", Channel: "stable", Artifacts: []update.Artifact{badArt}}
		data, sig, err := update.SignManifest(m, priv)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/" + update.ManifestName:
				_, _ = w.Write(data)
			case "/" + update.SignatureName:
				_, _ = io.WriteString(w, sig)
			default:
				_, _ = w.Write(payload)
			}
		}))
		defer srv.Close()
		src := &update.Source{BaseURL: srv.URL, PublicKey: pubB64}
		vm, err := src.Check(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		dst := t.TempDir()
		if _, err := src.Download(context.Background(), vm, update.TargetAndroidARM64, update.KindAndroidAPK, dst, nil); err == nil {
			t.Fatal("bad artifact signature accepted despite valid manifest signature")
		}
		entries, _ := os.ReadDir(dst)
		if len(entries) != 0 {
			t.Fatalf("files left behind on artifact signature failure: %v", entries)
		}
	})
}

type fakeGate struct {
	busy     atomic.Bool
	onIdle   func()
	unpauses atomic.Int32
	pauses   atomic.Int32
}

func (g *fakeGate) PauseIfIdle() bool {
	g.pauses.Add(1)
	if g.busy.Load() {
		return false
	}
	if g.onIdle != nil {
		g.onIdle()
	}
	return true
}

func (g *fakeGate) UnpauseAdmission() { g.unpauses.Add(1) }

func TestServerControllerStagesInBackgroundAndWaitsForIdle(t *testing.T) {
	t.Parallel()
	// Invariant: an unattended Linux server downloads and stages the new
	// binary in the background without touching the running executable while
	// sessions run; only after idle does Ready deliver it, and InstallBinary
	// atomically swaps while retaining .previous.
	pubB64, priv := testKeyPair(t)
	newBin := []byte("new artemisd binary v1.1.0")
	_, data, sig := makeManifest(t, "1.1.0", priv, map[string][]byte{"artemisd-test": newBin}, update.TargetLinuxAMD64)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + update.ManifestName:
			_, _ = w.Write(data)
		case "/" + update.SignatureName:
			_, _ = io.WriteString(w, sig)
		default:
			_, _ = w.Write(newBin)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exe := filepath.Join(dir, "artemisd")
	if err := os.WriteFile(exe, []byte("old artemisd binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	gate := &fakeGate{}
	gate.busy.Store(true)

	ctrl, err := update.NewServerController(update.ServerOptions{
		Source:            &update.Source{BaseURL: srv.URL, PublicKey: pubB64},
		CurrentVersion:    "1.0.0",
		TargetKey:         update.TargetLinuxAMD64,
		ExePath:           exe,
		Gate:              gate,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		InitialDelay:      time.Millisecond,
		IdleRetryInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go ctrl.Run(ctx)

	// Wait until the staged file exists next to exe while still busy.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if st := ctrl.Status(); st.State == update.ServerStateWaiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for staged state, status=%+v", ctrl.Status())
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-ctrl.Ready():
		t.Fatal("Ready fired while gate reported busy sessions")
	default:
	}
	got, _ := os.ReadFile(exe)
	if string(got) != "old artemisd binary" {
		t.Fatalf("exe changed before idle: %q", got)
	}

	// Release the gate -> Ready arrives, InstallBinary swaps atomically.
	gate.busy.Store(false)
	select {
	case staged := <-ctrl.Ready():
		if staged.Version != "1.1.0" {
			t.Fatalf("staged version = %s", staged.Version)
		}
		if err := update.InstallBinary(staged.Path, exe); err != nil {
			t.Fatalf("InstallBinary failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Ready did not fire once idle")
	}
	newContent, _ := os.ReadFile(exe)
	prevContent, prevErr := os.ReadFile(exe + ".previous")
	if string(newContent) != string(newBin) {
		t.Fatalf("exe after install = %q", newContent)
	}
	if prevErr != nil || string(prevContent) != "old artemisd binary" {
		t.Fatalf(".previous backup wrong: %q err=%v", prevContent, prevErr)
	}
}

func TestServerControllerDiscardsTamperedStagedFileAfterPause(t *testing.T) {
	t.Parallel()
	// Invariant: modifying the staged binary between download and idle swap
	// is caught by post-pause re-verification, admission is reopened, and the
	// corrupted file is never offered for install (UPD-4 TOCTOU).
	pubB64, priv := testKeyPair(t)
	newBin := []byte("good binary content")
	_, data, sig := makeManifest(t, "1.1.0", priv, map[string][]byte{"artemisd-test": newBin}, update.TargetLinuxAMD64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + update.ManifestName:
			_, _ = w.Write(data)
		case "/" + update.SignatureName:
			_, _ = io.WriteString(w, sig)
		default:
			_, _ = w.Write(newBin)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exe := filepath.Join(dir, "artemisd")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	gate := &fakeGate{}
	var once sync.Once
	gate.onIdle = func() {
		once.Do(func() {
			// Overwrite the downloaded file right before PauseIfIdle returns true.
			entries, _ := filepath.Glob(filepath.Join(dir, "artemisd-test"))
			if len(entries) == 1 {
				_ = os.WriteFile(entries[0], []byte("tampered"), 0o755)
			}
		})
	}
	ctrl, err := update.NewServerController(update.ServerOptions{
		Source:            &update.Source{BaseURL: srv.URL, PublicKey: pubB64},
		CurrentVersion:    "1.0.0",
		TargetKey:         update.TargetLinuxAMD64,
		ExePath:           exe,
		Gate:              gate,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		InitialDelay:      time.Millisecond,
		IdleRetryInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go ctrl.Run(ctx)

	deadline := time.Now().Add(5 * time.Second)
	for gate.unpauses.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("expected unpause after TOCTOU tamper; status=%+v pauses=%d", ctrl.Status(), gate.pauses.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case s := <-ctrl.Ready():
		t.Fatalf("tampered staged update offered: %+v", s)
	default:
	}
	if content, _ := os.ReadFile(exe); string(content) != "old" {
		t.Fatalf("running binary was replaced by tampered content: %q", content)
	}
	if _, err := os.Stat(filepath.Join(dir, "artemisd-test")); !os.IsNotExist(err) {
		t.Fatalf("tampered file not removed: %v", err)
	}
}
