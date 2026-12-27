package mobileui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/apkinstall"
	"github.com/ijkzen/artemis/internal/update"
)

type fakeMobileBackend struct {
	mu              sync.Mutex
	manifest        *update.Manifest
	checkErr        error
	downloadErr     error
	downloadHits    atomic.Int32
	requestedTarget []string
	canInstall      bool
	canErr          error
	settingsOpen    int
	installed       []string
	installErr      error
}

func (b *fakeMobileBackend) Check(context.Context) (*update.Manifest, error) {
	if b.checkErr != nil {
		return nil, b.checkErr
	}
	return b.manifest, nil
}

func (b *fakeMobileBackend) Download(_ context.Context, m *update.Manifest, target, dir string, progress func(int64, int64)) (string, error) {
	b.mu.Lock()
	b.requestedTarget = append(b.requestedTarget, target)
	b.mu.Unlock()
	// Mirror update.Source.Download: an unknown target fails before fetching.
	a := m.ArtifactFor(target, update.KindAndroidAPK)
	if a == nil {
		return "", fmt.Errorf("no artifact for target %s", target)
	}
	b.downloadHits.Add(1)
	if b.downloadErr != nil {
		return "", b.downloadErr
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, a.File)
	payload := []byte("verified apk bytes")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		return "", err
	}
	if progress != nil {
		progress(int64(len(payload)), int64(len(payload)))
	}
	return path, nil
}

func (b *fakeMobileBackend) CanInstall(context.Context) (bool, error) { return b.canInstall, b.canErr }
func (b *fakeMobileBackend) OpenInstallSettings(context.Context) error {
	b.mu.Lock()
	b.settingsOpen++
	b.mu.Unlock()
	return nil
}
func (b *fakeMobileBackend) Install(_ context.Context, path string) error {
	b.mu.Lock()
	b.installed = append(b.installed, path)
	b.mu.Unlock()
	return b.installErr
}

func mobileTestManifest(version string) *update.Manifest {
	artifacts := []update.Artifact{
		{Target: update.TargetAndroidARM64, Kind: update.KindAndroidAPK, File: "artemis-arm64-v8a.apk", Size: 19},
		{Target: update.TargetAndroidARM, Kind: update.KindAndroidAPK, File: "artemis-armeabi-v7a.apk", Size: 19},
		{Target: update.TargetAndroidX86_64, Kind: update.KindAndroidAPK, File: "artemis-x86_64.apk", Size: 19},
	}
	return &update.Manifest{
		Schema: 1, Version: version, Tag: "v" + version, Channel: "stable",
		Artifacts: artifacts,
	}
}

func TestMobileUpdaterSelectsDeviceABIAPKAndNeverCrossDownloads(t *testing.T) {
	t.Parallel()
	// Invariant: each Android device downloads only the APK matching its own
	// runtime ABI (target + filename + pre-set size); if the manifest lacks
	// this device's ABI target, the updater fails closed before downloading.
	u0 := newMobileUpdater(&fakeMobileBackend{}, nil, nil, t.TempDir(), nil, nil)
	if want := update.AndroidTargetForGOARCH(runtime.GOARCH); u0.target != want {
		t.Fatalf("default target = %q, want runtime-derived %q", u0.target, want)
	}
	u0.Close()

	cases := []struct {
		goarch, wantTarget, wantFile string
	}{
		{"arm64", update.TargetAndroidARM64, "artemis-arm64-v8a.apk"},
		{"arm", update.TargetAndroidARM, "artemis-armeabi-v7a.apk"},
		{"amd64", update.TargetAndroidX86_64, "artemis-x86_64.apk"},
	}
	for _, tc := range cases {
		t.Run(tc.goarch, func(t *testing.T) {
			t.Parallel()
			backend := &fakeMobileBackend{manifest: mobileTestManifest("2.5.0")}
			u := newMobileUpdater(backend, nil, nil, t.TempDir(), nil, nil)
			defer u.Close()
			u.currentVer = func() string { return "2.4.0" }
			u.target = update.AndroidTargetForGOARCH(tc.goarch)
			if err := u.checkNow(context.Background()); err != nil {
				t.Fatalf("checkNow failed: %v", err)
			}
			snap := u.Snapshot()
			if snap.State != mobileUpdateReady || filepath.Base(snap.APKPath) != tc.wantFile {
				t.Fatalf("selected APK = %q state=%s, want %s", snap.APKPath, snap.State, tc.wantFile)
			}
			backend.mu.Lock()
			gotTargets := append([]string(nil), backend.requestedTarget...)
			backend.mu.Unlock()
			if len(gotTargets) != 1 || gotTargets[0] != tc.wantTarget {
				t.Fatalf("backend requested targets = %v, want [%s]", gotTargets, tc.wantTarget)
			}
		})
	}

	// Manifest only carries arm64-v8a, but device is x86_64: refuse, do not download.
	onlyARM := mobileTestManifest("2.5.0")
	onlyARM.Artifacts = onlyARM.Artifacts[:1]
	backend := &fakeMobileBackend{manifest: onlyARM}
	u := newMobileUpdater(backend, nil, nil, t.TempDir(), nil, nil)
	defer u.Close()
	u.currentVer = func() string { return "2.4.0" }
	u.target = update.TargetAndroidX86_64
	if err := u.checkNow(context.Background()); err == nil {
		t.Fatal("missing device ABI target unexpectedly succeeded")
	}
	if backend.downloadHits.Load() != 0 || u.Snapshot().State != mobileUpdateError {
		t.Fatalf("downloaded foreign ABI APK or wrong state: hits=%d state=%+v", backend.downloadHits.Load(), u.Snapshot())
	}
}

func TestMobileUpdaterDownloadsThenWaitsForUserInstall(t *testing.T) {
	t.Parallel()
	// Invariant: Android auto-update downloads and verifies the APK in the
	// background and prompts the user, but NEVER invokes package installation
	// before the user asks; a newer check supersedes an older downloaded APK.
	backend := &fakeMobileBackend{manifest: mobileTestManifest("2.5.0"), canInstall: true}
	var mu sync.Mutex
	var prompted []string
	u := newMobileUpdater(backend, func() bool { return true }, nil, t.TempDir(), nil,
		func(v string) { mu.Lock(); prompted = append(prompted, v); mu.Unlock() })
	u.currentVer = func() string { return "2.4.0" }
	defer u.Close()

	if err := u.checkNow(context.Background()); err != nil {
		t.Fatalf("checkNow failed: %v", err)
	}
	snap := u.Snapshot()
	if snap.State != mobileUpdateReady || snap.Version != "2.5.0" || snap.APKPath == "" {
		t.Fatalf("ready snapshot wrong: %+v", snap)
	}
	backend.mu.Lock()
	installedBefore := len(backend.installed)
	backend.mu.Unlock()
	if installedBefore != 0 {
		t.Fatal("APK installed without user confirmation")
	}

	// User taps install (synchronous runner): installer called with exact APK.
	u.runInstall(snap.APKPath)
	backend.mu.Lock()
	installedAfter := append([]string(nil), backend.installed...)
	backend.mu.Unlock()
	if len(installedAfter) != 1 || installedAfter[0] != snap.APKPath || u.Snapshot().State != mobileUpdateLaunched {
		t.Fatalf("install after user tap wrong: %v state=%+v", installedAfter, u.Snapshot())
	}
	mu.Lock()
	gotPrompted := append([]string(nil), prompted...)
	mu.Unlock()
	if len(gotPrompted) != 1 {
		t.Fatalf("ready prompt count = %v, want once", gotPrompted)
	}
}

func TestMobileUpdaterUnknownSourcesPermissionAndIncompatibleAPK(t *testing.T) {
	t.Parallel()
	// Invariant: without Android install-unknown-apps permission, the updater
	// opens system settings and preserves the downloaded APK for a retry
	// without firing the installer; a signature/package mismatch surfaces a
	// dedicated incompatible flag and never reports launched.
	backend := &fakeMobileBackend{manifest: mobileTestManifest("2.5.0"), canInstall: false}
	u := newMobileUpdater(backend, nil, nil, t.TempDir(), nil, nil)
	defer u.Close()
	if err := u.checkNow(context.Background()); err != nil {
		t.Fatalf("checkNow failed: %v", err)
	}

	u.runInstall(u.Snapshot().APKPath)
	snap := u.Snapshot()
	if snap.State != mobileUpdateNeedsPermission || backend.settingsOpen != 1 || len(backend.installed) != 0 || snap.APKPath == "" {
		t.Fatalf("needs-permission flow wrong: snap=%+v settings=%d", snap, backend.settingsOpen)
	}

	// User grants permission and retries, but APK signature differs.
	backend.canInstall = true
	backend.installErr = apkinstall.ErrIncompatibleAPK
	u.runInstall(snap.APKPath)
	snap = u.Snapshot()
	if snap.State != mobileUpdateError || !snap.Incompatible {
		t.Fatalf("incompatible APK not flagged distinctly: %+v", snap)
	}
}

func TestMobileUpdaterForegroundClearsCompletedVersion(t *testing.T) {
	t.Parallel()
	// Invariant: once the app is back in the foreground on >= the candidate
	// version (updated process), stale ready state is cleared.
	u := newMobileUpdater(&fakeMobileBackend{}, func() bool { return true }, nil, t.TempDir(), nil, nil)
	defer u.Close()
	u.currentVer = func() string { return "2.5.0" }
	u.snap = mobileUpdateSnapshot{State: mobileUpdateReady, Version: "2.5.0", APKPath: "/tmp/x.apk"}
	u.onForeground()
	if snap := u.Snapshot(); snap.State != mobileUpdateUpToDate || snap.APKPath != "" {
		t.Fatalf("stale ready not cleared on foreground: %+v", snap)
	}
}

func TestMobileAboutUpdateRowsAndPromptSheet(t *testing.T) {
	dir := t.TempDir()
	m, err := NewMobile(MobileConfig{
		RegistryPath:  filepath.Join(dir, "registry.json"),
		SaveStatePath: filepath.Join(dir, "save.json"),
		PrefsPath:     filepath.Join(dir, "prefs.json"),
	})
	if err != nil {
		t.Fatalf("NewMobile: %v", err)
	}
	t.Cleanup(func() { _ = m.core.Close() })

	backend := &fakeMobileBackend{manifest: mobileTestManifest("2.6.0"), canInstall: true}
	u := newMobileUpdater(backend, func() bool { return true }, nil, dir,
		func() { m.onMain(func() {}) },
		func(v string) { m.updatePromptVersion = v; m.updatePromptOpen = true })
	u.currentVer = func() string { return "2.5.0" }
	defer u.Close()
	m.updater = u

	// 1. Page rows: auto-update row renders and About's Install button triggers install.
	pageTT := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() {
			m.mobileAutoCheckRow(c)
			m.mobileUpdateStatusBlock(c)
		})
	}, 420, 900)
	if !pageTT.HasText("Automatic updates") {
		t.Fatalf("auto-update row missing: %v", pageTT.Texts())
	}
	if err := u.checkNow(context.Background()); err != nil {
		t.Fatalf("checkNow: %v", err)
	}
	pageTT.Frame()
	if !pageTT.HasText("Version 2.6.0 has been downloaded") {
		t.Fatalf("page status did not show downloaded APK: %v", pageTT.Texts())
	}
	clickInstallUntilCalled(t, pageTT, backend)
	if u.Snapshot().State != mobileUpdateLaunched {
		// runInstall finishes after backend.Install; poll briefly for state.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && u.Snapshot().State != mobileUpdateLaunched {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if u.Snapshot().State != mobileUpdateLaunched {
		t.Fatalf("state after page Install = %+v", u.Snapshot())
	}

	// 2. Prompt sheet alone: Install button launches the installer once; Later cancels.
	backend2 := &fakeMobileBackend{canInstall: true}
	u2 := newMobileUpdater(backend2, func() bool { return true }, nil, t.TempDir(), nil, nil)
	defer u2.Close()
	u2.snap = mobileUpdateSnapshot{State: mobileUpdateReady, Version: "2.6.0", APKPath: filepath.Join(dir, "test-artemis.apk")}
	m.updater = u2
	m.updatePromptVersion = "2.6.0"
	m.updatePromptOpen = true

	sheetTT := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { m.updatePromptSheet(c) })
	}, 420, 900)
	settleMobileSheet(sheetTT)
	if !sheetTT.HasText("Android will open its package installer") {
		t.Fatalf("prompt sheet text missing: %v", sheetTT.Texts())
	}
	clickInstallUntilCalled(t, sheetTT, backend2)

	m.updatePromptOpen = true
	settleMobileSheet(sheetTT)
	info, ok := sheetTT.AccessByRole(ui.RoleButton, "Later")
	if !ok || info.Bounds.W <= 0 {
		t.Fatalf("Later button not visible: %v", sheetTT.Texts())
	}
	sheetTT.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	sheetTT.Frame()
	if m.updatePromptOpen {
		t.Fatal("Later did not close update prompt sheet")
	}
}

func clickInstallUntilCalled(t *testing.T, tt *ui.Tester, backend *fakeMobileBackend) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(100 * time.Millisecond)
		tt.Frame()
		backend.mu.Lock()
		n := len(backend.installed)
		backend.mu.Unlock()
		if n >= 1 {
			return
		}
		if info, ok := tt.AccessByRole(ui.RoleButton, "Install"); ok && info.Bounds.W > 0 && info.Bounds.H > 0 {
			tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
		}
	}
	t.Fatalf("Install click did not invoke backend.Install: %v", tt.Texts())
}
