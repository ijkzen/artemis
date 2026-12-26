package ui

import (
	"context"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// desktopUpdateState describes the desktop update controller's lifecycle.
// Downloads stage next to the .app via MyGo's installer, which swaps the whole
// bundle only after this process exits.
type desktopUpdateState string

const (
	updateStateIdle        desktopUpdateState = "idle"
	updateStateChecking    desktopUpdateState = "checking"
	updateStateDownloading desktopUpdateState = "downloading"
	updateStateReady       desktopUpdateState = "ready"
	updateStateUpToDate    desktopUpdateState = "up_to_date"
	updateStateDisabled    desktopUpdateState = "disabled"
	updateStateError       desktopUpdateState = "error"

	desktopUpdateInitialDelay = 15 * time.Second
	desktopUpdateInterval     = 6 * time.Hour
	desktopUpdateDialogWidth  = 440
	updatesReleasePageURL     = "https://github.com/ijkzen/artemis/releases/latest"
)

type desktopUpdateSnapshot struct {
	State     desktopUpdateState
	Version   string
	Received  int64
	Total     int64
	Notes     string
	LastError string
}

// desktopUpdateHandle is one found update that can be downloaded and staged
// in the background without affecting the running process.
type desktopUpdateHandle interface {
	Version() string
	Notes() string
	Stage(ctx context.Context, progress func(received, total int64)) error
}

// desktopUpdateBackend abstracts MyGo's updater singleton so unit tests and
// non-bundled test binaries never touch MyGo's global updater state.
type desktopUpdateBackend interface {
	Enabled() bool
	Check(ctx context.Context) (desktopUpdateHandle, error)
	Relaunch()
}

// desktopUpdater coordinates background checks, background staging and the
// once-per-version ready prompt. All fields except the injected callbacks
// and timing knobs are guarded by mu.
type desktopUpdater struct {
	backend     desktopUpdateBackend
	autoEnabled func() bool
	onChange    func()
	onReady     func(version string)
	initialWait time.Duration
	interval    time.Duration

	ctx    context.Context
	cancel context.CancelFunc

	mu        sync.Mutex
	snap      desktopUpdateSnapshot
	busy      bool
	stagedVer string
	prompted  map[string]bool
}

func newDesktopUpdater(backend desktopUpdateBackend, autoEnabled func() bool, onChange func(), onReady func(string)) *desktopUpdater {
	ctx, cancel := context.WithCancel(context.Background())
	u := &desktopUpdater{
		backend:     backend,
		autoEnabled: autoEnabled,
		onChange:    onChange,
		onReady:     onReady,
		initialWait: desktopUpdateInitialDelay,
		interval:    desktopUpdateInterval,
		ctx:         ctx,
		cancel:      cancel,
		prompted:    make(map[string]bool),
		snap:        desktopUpdateSnapshot{State: updateStateIdle},
	}
	if !backend.Enabled() {
		u.snap.State = updateStateDisabled
	}
	return u
}

func (u *desktopUpdater) Snapshot() desktopUpdateSnapshot {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.snap
}

func (u *desktopUpdater) Close() {
	u.cancel()
}

func (u *desktopUpdater) notify() {
	if u.onChange != nil {
		u.onChange()
	}
}

// Run checks after initialWait and then every interval until Close, honoring
// the user's automatic-updates preference and skipping once an update is
// already staged.
func (u *desktopUpdater) Run() {
	timer := time.NewTimer(u.initialWait)
	defer timer.Stop()
	for {
		select {
		case <-u.ctx.Done():
			return
		case <-timer.C:
		}
		if u.isAutoEnabled() && !u.isStaged() {
			_ = u.checkNow(u.ctx)
		}
		timer.Reset(u.interval)
	}
}

func (u *desktopUpdater) isAutoEnabled() bool {
	return u.autoEnabled == nil || u.autoEnabled()
}

func (u *desktopUpdater) isStaged() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.stagedVer != ""
}

// CheckAsync runs a manual or preference-triggered check in the background.
// Concurrent calls while one check/stage is running are ignored.
func (u *desktopUpdater) CheckAsync() {
	go func() { _ = u.checkNow(u.ctx) }()
}

func (u *desktopUpdater) checkNow(ctx context.Context) error {
	u.mu.Lock()
	if u.busy || u.stagedVer != "" {
		u.mu.Unlock()
		return nil
	}
	if !u.backend.Enabled() {
		u.snap.State = updateStateDisabled
		u.snap.LastError = ""
		u.mu.Unlock()
		u.notify()
		return nil
	}
	u.busy = true
	u.snap.State = updateStateChecking
	u.snap.LastError = ""
	u.mu.Unlock()
	u.notify()

	defer func() {
		u.mu.Lock()
		u.busy = false
		u.mu.Unlock()
		u.notify()
	}()

	h, err := u.backend.Check(ctx)
	if err != nil {
		u.mu.Lock()
		u.snap.State = updateStateError
		u.snap.LastError = err.Error()
		u.mu.Unlock()
		return err
	}
	if h == nil {
		u.mu.Lock()
		u.snap.State = updateStateUpToDate
		u.snap.Version = ""
		u.snap.LastError = ""
		u.mu.Unlock()
		return nil
	}

	version := h.Version()
	u.mu.Lock()
	u.snap.State = updateStateDownloading
	u.snap.Version = version
	u.snap.Notes = h.Notes()
	u.snap.Received = 0
	u.snap.Total = 0
	u.mu.Unlock()
	u.notify()

	var lastProgressAt time.Time
	progress := func(received, total int64) {
		u.mu.Lock()
		if u.stagedVer == "" {
			u.snap.Received = received
			u.snap.Total = total
		}
		u.mu.Unlock()
		if time.Since(lastProgressAt) >= 100*time.Millisecond || received == total {
			lastProgressAt = time.Now()
			u.notify()
		}
	}
	if err := h.Stage(ctx, progress); err != nil {
		u.mu.Lock()
		u.snap.State = updateStateError
		u.snap.LastError = err.Error()
		u.mu.Unlock()
		return err
	}

	u.mu.Lock()
	u.snap.State = updateStateReady
	u.snap.Received = u.snap.Total
	u.snap.LastError = ""
	u.stagedVer = version
	freshPrompt := !u.prompted[version]
	u.prompted[version] = true
	u.mu.Unlock()

	// Note: on stage completion, release locks before firing callbacks so
	// callbacks can read Snapshot or open the modal safely.
	if freshPrompt && u.onReady != nil {
		u.onReady(version)
	}
	return nil
}

// Relaunch asks MyGo to quit through the normal quit sequence (stopping the
// managed server and honoring busy confirmations) and reopen the updated
// bundle once MyGo's exit-swap helper has swapped it.
func (u *desktopUpdater) Relaunch() {
	u.backend.Relaunch()
}

// ensureDesktopUpdater returns the desktop's updater, constructing it lazily
// so tests that build a Desktop directly can inject a fake backend first.
func (d *Desktop) ensureDesktopUpdater() *desktopUpdater {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.updater != nil {
		return d.updater
	}
	d.updater = newDesktopUpdater(
		newMygoDesktopUpdateBackend(),
		func() bool {
			d.mu.Lock()
			defer d.mu.Unlock()
			return d.prefs.AutoCheckUpdates
		},
		func() { d.onMain(func() {}) },
		func(version string) {
			d.showWindow()
			d.onMain(func() {
				d.updateModalVersion = version
				d.updateModalOpen = true
			})
		},
	)
	return d.updater
}

func (d *Desktop) setAutoCheckUpdates(on bool) {
	d.mu.Lock()
	d.prefs.AutoCheckUpdates = on
	prefs := d.prefs
	u := d.updater
	d.mu.Unlock()
	go savePrefs(d.prefsPath, prefs)
	if on && u != nil {
		u.CheckAsync()
	}
}

// startDesktopUpdates launches the background update loop from startApp.
func (d *Desktop) startDesktopUpdates() {
	u := d.ensureDesktopUpdater()
	go u.Run()
}

// updatePromptDialog is the once-per-version prompt shown after a background
// download+stage completes. UI-thread state.
func (d *Desktop) updatePromptDialog(c *ui.Context) {
	if !d.updateModalOpen {
		return
	}
	t := c.Theme()
	version := d.updateModalVersion
	title := msg(c, "settings.about.updateReadyTitle", nil)
	dialog, dismissed := clientui.Modal(c, "desktop-update-ready", true, func() {
		ui.Text(c, title).Bold().FontSize(15).Role(ui.RoleHeading).Level(2)
		ui.Text(c, msg(c, "settings.about.updateReadyBody", map[string]any{"version": version})).FontSize(14)
		ui.Text(c, msg(c, "settings.about.updateLaterNote", nil)).
			FontSize(12).TextColor(t.TextMuted)
		ui.Row(c).Gap(clientui.Space8).AlignItems(ui.Center).Justify(ui.End).Children(func() {
			if ui.Button(c, msg(c, "settings.about.later", nil)).Clicked() {
				d.updateModalOpen = false
			}
			if ui.PrimaryButton(c, msg(c, "settings.about.upgradeNow", nil)).AutoFocus().Clicked() {
				d.updateModalOpen = false
				d.ensureDesktopUpdater().Relaunch()
			}
		})
	})
	dialog.Width(desktopUpdateDialogWidth).Label(title)
	if dismissed {
		d.updateModalOpen = false
	}
}

// aboutUpdatesCard is the update settings card appended on About & Updates.
func (d *Desktop) aboutUpdatesCard(c *ui.Context) {
	u := d.ensureDesktopUpdater()
	snap := u.Snapshot()
	d.mu.Lock()
	autoOn := d.prefs.AutoCheckUpdates
	d.mu.Unlock()

	clientui.SettingsCard(c, func() {
		autoRow := clientui.SettingsRow(c, msg(c, "settings.about.autoCheckLabel", nil), clientui.SettingsRowOptions{
			Description: msg(c, "settings.about.autoCheckDesc", nil),
			Highlight:   d.jumpActive("about.autoCheck"),
			Control: func() {
				on := autoOn
				clientui.Switch(c, &on)
				if on != autoOn {
					d.setAutoCheckUpdates(on)
				}
			},
		})
		d.jumpScroll(autoRow, "about.autoCheck")

		busy := snap.State == updateStateChecking || snap.State == updateStateDownloading
		clientui.SettingsRow(c, msg(c, "settings.about.statusLabel", nil), clientui.SettingsRowOptions{
			TopDivider:  true,
			Description: updateStatusDescription(c, snap),
			Detail: func() {
				if snap.LastError != "" {
					settingsError(c, snap.LastError)
				}
			},
			Control: func() {
				switch snap.State {
				case updateStateReady:
					if ui.PrimaryButton(c, msg(c, "settings.about.upgradeNow", nil)).Clicked() {
						u.Relaunch()
					}
				case updateStateDisabled:
					if ui.Button(c, msg(c, "settings.about.downloadPage", nil)).Clicked() {
						_ = openReleasesPage()
					}
				default:
					if ui.Button(c, msg(c, "settings.about.checkUpdates", nil)).Disabled(busy).Clicked() && !busy {
						u.CheckAsync()
					}
				}
			},
		})
	})
}

func updateStatusDescription(c *ui.Context, snap desktopUpdateSnapshot) string {
	switch snap.State {
	case updateStateChecking:
		return msg(c, "settings.about.statusChecking", nil)
	case updateStateDownloading:
		if snap.Total > 0 {
			percent := int(snap.Received * 100 / snap.Total)
			return msg(c, "settings.about.statusDownloading", map[string]any{"version": snap.Version, "percent": percent})
		}
		return msg(c, "settings.about.statusDownloadingNoPercent", map[string]any{"version": snap.Version})
	case updateStateReady:
		return msg(c, "settings.about.statusReady", map[string]any{"version": snap.Version})
	case updateStateUpToDate:
		return msg(c, "settings.about.statusUpToDate", nil)
	case updateStateDisabled:
		return msg(c, "settings.about.statusDisabled", nil)
	case updateStateError:
		return msg(c, "settings.about.statusError", nil)
	default:
		return msg(c, "settings.about.statusIdle", nil)
	}
}
