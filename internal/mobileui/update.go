package mobileui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/apkinstall"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/update"
	"github.com/ijkzen/artemis/internal/version"
)

// mobileUpdateState is the Android update controller's state.
type mobileUpdateState string

const (
	mobileUpdateIdle            mobileUpdateState = "idle"
	mobileUpdateChecking        mobileUpdateState = "checking"
	mobileUpdateDownloading     mobileUpdateState = "downloading"
	mobileUpdateReady           mobileUpdateState = "ready"
	mobileUpdateUpToDate        mobileUpdateState = "up_to_date"
	mobileUpdateInstalling      mobileUpdateState = "installing"
	mobileUpdateNeedsPermission mobileUpdateState = "needs_permission"
	mobileUpdateLaunched        mobileUpdateState = "launched"
	mobileUpdateDisabled        mobileUpdateState = "disabled"
	mobileUpdateError           mobileUpdateState = "error"

	mobileUpdateInitialDelay = 20 * time.Second
	mobileUpdateInterval     = 24 * time.Hour
)

type mobileUpdateSnapshot struct {
	State        mobileUpdateState
	Version      string
	APKPath      string
	Received     int64
	Total        int64
	LastError    string
	Incompatible bool
}

// mobileUpdateBackend abstracts GitHub download and native APK installation
// so tests run on desktop without MyGo's native plugin bridge.
type mobileUpdateBackend interface {
	Check(ctx context.Context) (*update.Manifest, error)
	Download(ctx context.Context, m *update.Manifest, target, dir string, progress func(int64, int64)) (string, error)
	CanInstall(ctx context.Context) (bool, error)
	OpenInstallSettings(ctx context.Context) error
	Install(ctx context.Context, path string) error
}

type androidUpdateBackend struct{ src *update.Source }

func (b *androidUpdateBackend) Check(ctx context.Context) (*update.Manifest, error) {
	return b.src.Check(ctx)
}
func (b *androidUpdateBackend) Download(ctx context.Context, m *update.Manifest, target, dir string, progress func(int64, int64)) (string, error) {
	return b.src.Download(ctx, m, target, update.KindAndroidAPK, dir, progress)
}
func (b *androidUpdateBackend) CanInstall(ctx context.Context) (bool, error) {
	return apkinstall.CanRequestInstalls(ctx)
}
func (b *androidUpdateBackend) OpenInstallSettings(ctx context.Context) error {
	return apkinstall.OpenInstallPermission(ctx)
}
func (b *androidUpdateBackend) Install(ctx context.Context, path string) error {
	return apkinstall.Install(ctx, path)
}

type mobileUpdater struct {
	backend     mobileUpdateBackend
	supportedFn func() bool
	autoEnabled func() bool
	currentVer  func() string
	target      string
	dir         string
	onChange    func()
	onReady     func(version string)
	initialWait time.Duration
	interval    time.Duration

	ctx    context.Context
	cancel context.CancelFunc

	mu         sync.Mutex
	snap       mobileUpdateSnapshot
	busy       bool
	installing bool
	prompted   map[string]bool
}

func newMobileUpdater(backend mobileUpdateBackend, supportedFn func() bool, autoEnabled func() bool, dir string, onChange func(), onReady func(string)) *mobileUpdater {
	ctx, cancel := context.WithCancel(context.Background())
	u := &mobileUpdater{
		backend:     backend,
		supportedFn: supportedFn,
		autoEnabled: autoEnabled,
		currentVer:  func() string { return version.Version },
		target:      update.AndroidTargetForGOARCH(runtime.GOARCH),
		dir:         dir,
		onChange:    onChange,
		onReady:     onReady,
		initialWait: mobileUpdateInitialDelay,
		interval:    mobileUpdateInterval,
		ctx:         ctx,
		cancel:      cancel,
		prompted:    make(map[string]bool),
		snap:        mobileUpdateSnapshot{State: mobileUpdateIdle},
	}
	if !u.isSupported() {
		u.snap.State = mobileUpdateDisabled
	}
	return u
}

func (u *mobileUpdater) Snapshot() mobileUpdateSnapshot {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.snap
}

func (u *mobileUpdater) Close() { u.cancel() }

func (u *mobileUpdater) isSupported() bool { return u.supportedFn == nil || u.supportedFn() }

func (u *mobileUpdater) isAutoEnabled() bool {
	return u.autoEnabled == nil || u.autoEnabled()
}

func (u *mobileUpdater) notify() {
	if u.onChange != nil {
		u.onChange()
	}
}

// Run performs background check+download cycles until Close. The download
// finishes before the prompt is raised; an already downloaded APK is never
// downloaded twice.
func (u *mobileUpdater) Run() {
	timer := time.NewTimer(u.initialWait)
	defer timer.Stop()
	for {
		select {
		case <-u.ctx.Done():
			return
		case <-timer.C:
		}
		if u.isSupported() && u.isAutoEnabled() && !u.isReady() {
			_ = u.checkNow(u.ctx)
		}
		timer.Reset(u.interval)
	}
}

func (u *mobileUpdater) isReady() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.snap.APKPath != ""
}

// CheckAsync starts a manual or auto check off the UI thread. Concurrent
// checks while one is running are ignored.
func (u *mobileUpdater) CheckAsync() {
	go func() { _ = u.checkNow(u.ctx) }()
}

func (u *mobileUpdater) checkNow(ctx context.Context) error {
	u.mu.Lock()
	if u.busy {
		u.mu.Unlock()
		return nil
	}
	if !u.isSupported() {
		u.snap.State = mobileUpdateDisabled
		u.mu.Unlock()
		u.notify()
		return nil
	}
	// An APK already verified on disk is reused without re-downloading; only
	// re-check for a newer manifest when the user explicitly checks. Manual
	// and auto checks go through Check so a newer tag supersedes a staged APK.
	u.busy = true
	u.snap.State = mobileUpdateChecking
	u.snap.LastError = ""
	u.mu.Unlock()
	u.notify()

	defer func() {
		u.mu.Lock()
		u.busy = false
		u.mu.Unlock()
		u.notify()
	}()

	m, err := u.backend.Check(ctx)
	if err != nil {
		u.setError(err, false)
		return err
	}
	cur := u.currentVer()
	if update.Compare(m.Version, cur) <= 0 {
		u.mu.Lock()
		u.snap.State = mobileUpdateUpToDate
		u.snap.Version = ""
		u.snap.APKPath = ""
		u.snap.LastError = ""
		u.snap.Incompatible = false
		u.mu.Unlock()
		return nil
	}

	art := m.ArtifactFor(u.target, update.KindAndroidAPK)
	if art == nil {
		err := errors.New("release manifest has no android APK artifact for device target " + u.target)
		u.setError(err, false)
		return err
	}
	u.mu.Lock()
	u.snap.State = mobileUpdateDownloading
	u.snap.Version = m.Version
	u.snap.Received = 0
	u.snap.Total = art.Size
	u.snap.LastError = ""
	u.snap.Incompatible = false
	u.mu.Unlock()
	u.notify()

	var lastAt time.Time
	progress := func(received, total int64) {
		u.mu.Lock()
		u.snap.Received = received
		u.snap.Total = total
		u.mu.Unlock()
		if time.Since(lastAt) >= 150*time.Millisecond || received == total {
			lastAt = time.Now()
			u.notify()
		}
	}
	path, err := u.backend.Download(ctx, m, u.target, u.dir, progress)
	if err != nil {
		u.setError(err, false)
		return err
	}

	u.mu.Lock()
	u.snap.State = mobileUpdateReady
	u.snap.APKPath = path
	u.snap.Received = u.snap.Total
	u.snap.LastError = ""
	u.snap.Incompatible = false
	fresh := !u.prompted[m.Version]
	u.prompted[m.Version] = true
	u.mu.Unlock()
	if fresh && u.onReady != nil {
		u.onReady(m.Version)
	}
	return nil
}

func (u *mobileUpdater) setError(err error, incompatible bool) {
	u.mu.Lock()
	u.snap.State = mobileUpdateError
	u.snap.LastError = err.Error()
	u.snap.Incompatible = incompatible
	u.mu.Unlock()
}

// InstallAsync checks Android's unknown-sources permission and, when
// granted, launches the system installer from a background goroutine. When
// permission is missing it opens the system settings page and records the
// needs_permission state so the user can retry after granting it.
func (u *mobileUpdater) InstallAsync() {
	u.mu.Lock()
	path := u.snap.APKPath
	if path == "" || u.installing {
		u.mu.Unlock()
		return
	}
	u.installing = true
	u.mu.Unlock()
	go u.runInstall(path)
}

func (u *mobileUpdater) runInstall(path string) {
	defer func() {
		u.mu.Lock()
		u.installing = false
		u.mu.Unlock()
		u.notify()
	}()

	can, err := u.backend.CanInstall(u.ctx)
	if err != nil {
		u.setError(err, false)
		return
	}
	if !can {
		if err := u.backend.OpenInstallSettings(u.ctx); err != nil {
			u.setError(err, false)
			return
		}
		u.mu.Lock()
		u.snap.State = mobileUpdateNeedsPermission
		u.snap.LastError = ""
		u.mu.Unlock()
		return
	}

	u.mu.Lock()
	u.snap.State = mobileUpdateInstalling
	u.snap.LastError = ""
	u.snap.Incompatible = false
	u.mu.Unlock()
	u.notify()

	err = u.backend.Install(u.ctx, path)
	if err != nil {
		u.setError(err, errors.Is(err, apkinstall.ErrIncompatibleAPK))
		return
	}
	u.mu.Lock()
	u.snap.State = mobileUpdateLaunched
	u.snap.LastError = ""
	u.mu.Unlock()
}

// onForeground drops stale ready states if the app was updated and relaunched
// onto the candidate version (or a newer one).
func (u *mobileUpdater) onForeground() {
	u.mu.Lock()
	if u.snap.Version != "" && update.Compare(u.snap.Version, u.currentVer()) <= 0 && u.snap.State != mobileUpdateChecking && u.snap.State != mobileUpdateDownloading {
		u.snap = mobileUpdateSnapshot{State: mobileUpdateUpToDate}
		u.mu.Unlock()
		u.notify()
		return
	}
	u.mu.Unlock()
}

// ensureMobileUpdater lazily constructs the Android updater so tests can
// inject their own u into m.updater first.
func (m *Mobile) ensureMobileUpdater() *mobileUpdater {
	m.mu.Lock()
	if m.updater != nil {
		u := m.updater
		m.mu.Unlock()
		return u
	}
	m.mu.Unlock()

	// Build outside m.mu: callbacks capture m and acquire m.mu only later.
	u := newMobileUpdater(
		&androidUpdateBackend{src: mobileUpdateSourceFromEnv()},
		func() bool {
			return apkinstall.Supported() && update.EmbeddedPublicKey() != "" && !update.IsDevVersion(version.Version)
		},
		func() bool {
			m.mu.Lock()
			defer m.mu.Unlock()
			return m.prefs.AutoCheckUpdates
		},
		filepath.Join(filepath.Dir(m.prefsPath), "updates"),
		func() { m.onMain(func() {}) },
		func(v string) {
			m.onMain(func() {
				m.updatePromptVersion = v
				m.updatePromptOpen = true
			})
		},
	)
	m.mu.Lock()
	if m.updater == nil {
		m.updater = u
	}
	got := m.updater
	m.mu.Unlock()
	return got
}

func mobileUpdateSourceFromEnv() *update.Source {
	s := &update.Source{UserAgent: "artemis-android"}
	if base := strings.TrimSpace(os.Getenv("ARTEMIS_UPDATE_BASE_URL")); base != "" {
		s.BaseURL = base
	}
	return s
}

func (m *Mobile) setMobileAutoCheckUpdates(on bool) {
	m.mu.Lock()
	m.prefs.AutoCheckUpdates = on
	prefs := m.prefs
	u := m.updater
	path := m.prefsPath
	m.mu.Unlock()
	go savePrefs(path, prefs)
	if on && u != nil {
		u.CheckAsync()
	}
}

func (m *Mobile) startMobileUpdates() {
	u := m.ensureMobileUpdater()
	go u.Run()
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { u.Close() })
}

// mobileAutoCheckRow is the automatic-update preference row on About.
func (m *Mobile) mobileAutoCheckRow(c *ui.Context) {
	t := c.Theme()
	m.mu.Lock()
	enabled := m.prefs.AutoCheckUpdates
	m.mu.Unlock()
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Row(c).FillWidth().MinHeight(44).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).Gap(4).Children(func() {
				ui.Text(c, msg(c, "settings.about.autoCheckLabel", nil)).FontWeight(600).FontSize(16)
				ui.Text(c, msg(c, "settings.about.autoCheckDesc", nil)).FontSize(13).
					TextColor(t.TextMuted).LineHeight(1.45)
			})
			on := enabled
			clientui.Switch(c.Key("settings-auto-update"), &on).
				Label(msg(c, "settings.about.autoCheckLabel", nil))
			if on != enabled {
				m.setMobileAutoCheckUpdates(on)
			}
		})
	})
}

// mobileUpdateStatusBlock is the Android update status and primary action row.
func (m *Mobile) mobileUpdateStatusBlock(c *ui.Context) {
	t := c.Theme()
	u := m.ensureMobileUpdater()
	snap := u.Snapshot()
	busy := snap.State == mobileUpdateChecking || snap.State == mobileUpdateDownloading || snap.State == mobileUpdateInstalling
	actionLabel := ""
	actionPrimary := true
	switch snap.State {
	case mobileUpdateReady, mobileUpdateNeedsPermission, mobileUpdateLaunched:
		actionLabel = msg(c, "settings.about.installNow", nil)
	case mobileUpdateError:
		if snap.APKPath != "" {
			actionLabel = msg(c, "settings.about.installNow", nil)
		} else {
			actionLabel = msg(c, "settings.about.checkUpdates", nil)
		}
	case mobileUpdateDisabled:
		actionLabel = ""
	default:
		actionLabel = msg(c, "settings.about.checkUpdates", nil)
		actionPrimary = false
	}

	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Text(c, msg(c, "settings.about.statusLabel", nil)).FontWeight(600).FontSize(16)
		ui.Text(c, mobileUpdateStatusText(c, snap)).FontSize(13).TextColor(t.TextMuted).LineHeight(1.45)
		if snap.Incompatible {
			ui.Text(c, msg(c, "settings.about.installIncompatible", nil)).FontSize(12).
				TextColor(t.Danger).Role(ui.RoleAlert).Label(msg(c, "settings.about.installIncompatible", nil))
		} else if snap.LastError != "" {
			ui.Text(c, snap.LastError).FontSize(12).TextColor(t.Danger).Role(ui.RoleAlert).Label(snap.LastError)
		}
		if actionLabel != "" {
			ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
				btn := clientui.TouchButton(c, clientui.TouchButtonOptions{
					Key: "settings-update-action", Label: actionLabel, Primary: actionPrimary, Disabled: busy,
				})
				if btn.Clicked() && !busy {
					canInstallNow := (snap.State == mobileUpdateReady || snap.State == mobileUpdateNeedsPermission || snap.State == mobileUpdateLaunched || snap.State == mobileUpdateError) && snap.APKPath != ""
					if canInstallNow {
						u.InstallAsync()
					} else {
						u.CheckAsync()
					}
				}
			})
		}
	})
}

func mobileUpdateStatusText(c *ui.Context, snap mobileUpdateSnapshot) string {
	switch snap.State {
	case mobileUpdateChecking:
		return msg(c, "settings.about.statusChecking", nil)
	case mobileUpdateDownloading:
		if snap.Total > 0 {
			return msg(c, "settings.about.statusDownloading", map[string]any{"version": snap.Version, "percent": int(snap.Received * 100 / snap.Total)})
		}
		return msg(c, "settings.about.statusDownloadingNoPercent", map[string]any{"version": snap.Version})
	case mobileUpdateReady:
		return msg(c, "settings.about.androidReadyBody", map[string]any{"version": snap.Version})
	case mobileUpdateInstalling:
		return msg(c, "settings.about.statusInstalling", nil)
	case mobileUpdateNeedsPermission:
		return msg(c, "settings.about.needsInstallPermission", nil)
	case mobileUpdateLaunched:
		return msg(c, "settings.about.systemInstallerOpened", nil)
	case mobileUpdateUpToDate:
		return msg(c, "settings.about.statusUpToDate", nil)
	case mobileUpdateDisabled:
		return msg(c, "settings.about.statusDisabled", nil)
	case mobileUpdateError:
		return msg(c, "settings.about.statusError", nil)
	default:
		return msg(c, "settings.about.statusIdle", nil)
	}
}

// updatePromptSheet mounts once at shell root (via settingsOverlays) so it
// survives navigation and never mounts twice during router transitions.
func (m *Mobile) updatePromptSheet(c *ui.Context) {
	version := m.updatePromptVersion
	title := msg(c, "settings.about.updateReadyTitle", nil)
	m.settingsSheet(c, &m.updatePromptOpen, title, func() {
		ui.Text(c, msg(c, "settings.about.androidReadyBody", map[string]any{"version": version})).FontSize(16)
		ui.Text(c, msg(c, "settings.about.androidSystemNote", nil)).
			FontSize(13).TextColor(c.Theme().TextMuted).LineHeight(1.45)
		settingsButtons(c, settingsActions{
			cancelKey: "update-later", cancelLabel: msg(c, "settings.about.later", nil),
			onCancel:  func() { m.updatePromptOpen = false },
			actionKey: "update-install", actionLabel: msg(c, "settings.about.installNow", nil),
			onAction: func() {
				m.updatePromptOpen = false
				m.ensureMobileUpdater().InstallAsync()
			},
		})
	})
}
