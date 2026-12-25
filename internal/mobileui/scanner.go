package mobileui

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The mobile QR scanner pairs a new server by reading the artemis://pair
// payload encoded in the invite QR. Camera permission is checked/requested
// before a preview is created (plugins/camera alone leaves a blank preview on
// denial). A valid link stops the camera at once and hands the link to the
// shared probe -> confirm -> claim pipeline (beginPairLinkConfirmation), so
// scanning never bypasses the server's pinned certificate probe or the
// explicit Pair confirmation.

// Scanner stages stored in Mobile.scanState (guarded by m.mu).
const (
	scanStageChecking    = "checking"
	scanStageRequesting  = "requesting"
	scanStageStarting    = "starting"
	scanStagePaused      = "paused"
	scanStageReady       = "ready"
	scanStageHandling    = "handling"
	scanStageDenied      = "denied"
	scanStageUnsupported = "unsupported"
)

// cameraPermStatus mirrors permissionflow's status without importing that
// plugin into non-phone builds (where only stdlib errors and camera apply).
type cameraPermStatus uint8

const (
	permUnknown cameraPermStatus = iota
	permNotDetermined
	permGranted
	permDenied
	permUnsupported
)

// scannerSession abstracts one live camera preview. The real implementation
// wraps *camera.Camera; tests inject a fake session without native views.
type scannerSession interface {
	previewSource() ui.NativeWebView
	close()
}

// scannerBackend is the seam between the scanner state machine and the
// platform's camera / permission plugins. Blocking permission calls must only
// run from background goroutines.
type scannerBackend interface {
	checkPermission(ctx context.Context) (cameraPermStatus, error)
	requestPermission(ctx context.Context) (cameraPermStatus, error)
	openSettings() error
	startPreview(win *mygo.Window, onCode func(string)) (scannerSession, error)
}

// openServerScanner opens the scanner overlay from the home More menu and
// starts the permission -> preview flow.
func (m *Mobile) openServerScanner() {
	m.startScanPermissionFlow()
}

// closeServerScanner dismisses the scanner overlay and stops its camera.
// Pure state + session teardown so callbacks inside the UI build pass never
// re-enter m.viewMu via onMain.
func (m *Mobile) closeServerScanner() {
	m.mu.Lock()
	m.scanOpen = false
	m.scanSeq++
	m.scanState = ""
	m.scanPermErr = ""
	m.scanInvalid = false
	sess := m.detachScanSessionLocked()
	m.mu.Unlock()
	if sess != nil {
		sess.close()
	}
}

// startScanPermissionFlow (re)opens the scanner state and starts a fresh
// permission check off the UI thread, invalidating all earlier in-flight work.
func (m *Mobile) startScanPermissionFlow() {
	m.mu.Lock()
	m.scanOpen = true
	m.scanSeq++
	seq := m.scanSeq
	m.scanState = scanStageChecking
	m.scanPermErr = ""
	m.scanInvalid = false
	old := m.detachScanSessionLocked()
	backend := m.scannerBackend
	if backend == nil {
		backend = defaultScannerBackend()
		m.scannerBackend = backend
	}
	m.mu.Unlock()
	if old != nil {
		old.close()
	}
	// No synchronous m.onMain here: button handlers call this inside the
	// build pass. The worker goroutine repaints on completion off that pass.
	go m.runScanPermissionFlow(seq, backend)
}

func (m *Mobile) runScanPermissionFlow(seq uint64, backend scannerBackend) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st, err := backend.checkPermission(ctx)
	if err == nil && (st == permNotDetermined || st == permUnknown) {
		if !m.setScanStage(seq, scanStageRequesting, "") {
			return
		}
		st, err = backend.requestPermission(ctx)
	}
	if errors.Is(err, errors.ErrUnsupported) {
		m.setScanStage(seq, scanStageUnsupported, "")
		return
	}
	if err != nil {
		m.setScanStage(seq, scanStageUnsupported, err.Error())
		return
	}
	switch st {
	case permDenied:
		m.setScanStage(seq, scanStageDenied, "")
	case permUnsupported:
		m.setScanStage(seq, scanStageUnsupported, "")
	case permGranted:
		m.startScanPreview(seq, backend)
	default:
		// Unknown after asking (e.g. prompt dismissed): give the explicit
		// permission explanation with retry and settings actions.
		m.setScanStage(seq, scanStageDenied, "")
	}
}

// setScanStage records a non-preview stage for the still-current scan session
// and closes any superseded preview session outside the lock.
func (m *Mobile) setScanStage(seq uint64, stage, errText string) bool {
	m.mu.Lock()
	if !m.scanOpen || m.scanSeq != seq {
		m.mu.Unlock()
		return false
	}
	m.scanState = stage
	m.scanPermErr = errText
	old := m.detachScanSessionLocked()
	m.mu.Unlock()
	if old != nil {
		old.close()
	}
	m.repaintScan()
	return true
}

// startScanPreview builds the camera preview for the current session. Real
// camera.New dispatches its native plugin view creation onto MyGo's main loop
// internally; no m.onMain wrapper is held here, avoiding nested main-thread
// callbacks in headless tests.
func (m *Mobile) startScanPreview(seq uint64, backend scannerBackend) {
	m.mu.Lock()
	if !m.scanOpen || m.scanSeq != seq {
		m.mu.Unlock()
		return
	}
	m.scanState = scanStageStarting
	win := m.win
	m.mu.Unlock()
	m.repaintScan()

	sess, err := backend.startPreview(win, func(text string) {
		m.handleScannedCode(seq, text)
	})

	m.mu.Lock()
	if !m.scanOpen || m.scanSeq != seq {
		m.mu.Unlock()
		if sess != nil {
			sess.close()
		}
		return
	}
	if err != nil || sess == nil {
		old := m.detachScanSessionLocked()
		m.scanState = scanStageUnsupported
		m.scanPermErr = ""
		if err != nil && !errors.Is(err, errors.ErrUnsupported) {
			m.scanPermErr = err.Error()
		}
		m.mu.Unlock()
		if old != nil {
			old.close()
		}
		if sess != nil {
			sess.close()
		}
		m.repaintScan()
		return
	}
	old := m.detachScanSessionLocked()
	m.scanSession = sess
	m.scanState = scanStageReady
	m.scanPermErr = ""
	m.scanInvalid = false
	m.mu.Unlock()
	if old != nil {
		old.close()
	}
	m.repaintScan()
}

// handleScannedCode receives one decoded QR string from the camera's OnCode
// callback (main thread) or a test fake. Invalid codes keep scanning and show
// an inline hint; a valid pair link atomically claims this session so further
// callbacks for it are ignored, stops the camera, and opens confirmation.
func (m *Mobile) handleScannedCode(seq uint64, text string) {
	link := strings.TrimSpace(text)
	payload, err := clientkit.ParsePairLink(link)
	if err != nil {
		m.mu.Lock()
		if m.scanOpen && m.scanSeq == seq && m.scanState == scanStageReady {
			m.scanInvalid = true
		} else {
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
		m.repaintScan()
		return
	}

	m.mu.Lock()
	if !m.scanOpen || m.scanSeq != seq || m.scanState != scanStageReady {
		m.mu.Unlock()
		return
	}
	m.scanState = scanStageHandling
	sess := m.detachScanSessionLocked()
	m.scanOpen = false
	m.scanSeq++
	m.scanInvalid = false
	m.scanPermErr = ""
	m.mu.Unlock()

	if sess != nil {
		sess.close()
	}
	m.repaintScan()
	m.beginPairLinkConfirmation(link, payload)
}

// openScannerSystemSettings opens the phone's settings page for camera access
// without blocking the UI thread; onAppActive restarts the check on return.
func (m *Mobile) openScannerSystemSettings() {
	m.mu.Lock()
	backend := m.scannerBackend
	m.mu.Unlock()
	if backend == nil {
		return
	}
	go func() {
		err := backend.openSettings()
		m.mu.Lock()
		if err != nil && m.scanOpen {
			m.scanPermErr = err.Error()
		}
		m.mu.Unlock()
		m.repaintScan()
	}()
}

// openPasteInsteadOfScan leaves the scanner and opens the editable paste-link
// sheet (also the fallback on devices/windows without a usable camera).
func (m *Mobile) openPasteInsteadOfScan() {
	m.closeServerScanner()
	m.resetPaste()
	m.mu.Lock()
	m.pasteOpen = true
	m.mu.Unlock()
}

// pauseServerScanner stops camera capture when the app leaves the foreground
// (backgrounding or jumping to system Settings to grant camera access).
func (m *Mobile) pauseServerScanner() {
	m.mu.Lock()
	open := m.scanOpen
	var sess scannerSession
	if open {
		m.scanState = scanStagePaused
		m.scanSeq++
		sess = m.detachScanSessionLocked()
	}
	m.mu.Unlock()
	if sess != nil {
		sess.close()
	}
	if open {
		m.repaintScan()
	}
}

// resumeServerScanner restarts permission check and preview on returning to
// the foreground, so granting camera in system Settings resumes automatically.
func (m *Mobile) resumeServerScanner() {
	m.mu.Lock()
	open := m.scanOpen
	m.mu.Unlock()
	if open {
		m.startScanPermissionFlow()
	}
}

// detachScanSessionLocked clears and returns the active session. Caller holds
// m.mu and must close the returned session after unlocking.
func (m *Mobile) detachScanSessionLocked() scannerSession {
	sess := m.scanSession
	m.scanSession = nil
	return sess
}

// repaintScan schedules a UI repaint. Never call while holding m.mu or from
// inside another m.onMain callback (headless m.onMain takes viewMu inline).
func (m *Mobile) repaintScan() {
	m.onMain(func() {})
}

// serverScannerView renders the full-screen modal scanner overlay at the
// shell root. Unlike clientui.Modal there is no centered card and no scrim
// click-to-close: the camera surface fills the body, Escape / Android back
// and the bottom Cancel button close it.
func (m *Mobile) serverScannerView(c *ui.Context) {
	m.mu.Lock()
	open := m.scanOpen
	stage := m.scanState
	permErr := m.scanPermErr
	invalid := m.scanInvalid
	sess := m.scanSession
	m.mu.Unlock()

	if !open {
		// Defensive cleanup if open was cleared directly (e.g. a fixture).
		m.mu.Lock()
		leftover := m.detachScanSessionLocked()
		m.mu.Unlock()
		if leftover != nil {
			leftover.close()
		}
		return
	}

	t := c.Theme()
	scale := clientui.TextScale(c)
	topInset, _, bottomInset, _ := c.SafeArea()
	title := msg(c, "mobile.scan.title", nil)
	w, h := c.Size()

	dismissed := false
	ui.Overlay(c, func() {
		back := ui.Box(c.Key("server-scanner-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(t.Background).Modal()
		dismissed = back.OverlayShortcut(0, ui.KeyEscape)
		panel := ui.Column(c.Key("server-scanner-panel")).Role(ui.RoleDialog).Label(title).
			Width(w).Height(h).Background(t.Background)
		panel.Clicked()
		panel.AttachTo(back, ui.AnchorCenter, ui.AnchorCenter)
		panel.Children(func() {
			ui.Column(c).FillWidth().Grow(1).
				Padding(topInset, clientui.Space16, bottomInset, clientui.Space16).Gap(clientui.Space12).Children(func() {
				ui.Row(c).FillWidth().MinHeight(56).AlignItems(ui.Center).Children(func() {
					ui.Text(c, title).FontSize(20 * scale).FontWeight(600).Role(ui.RoleHeading).Level(1).Grow(1)
				})

				switch stage {
				case scanStageReady, scanStageStarting, scanStageHandling:
					scanPreviewBody(c, sess, title)
				default:
					scanStatusBody(c, stage, permErr, scale)
				}

				// Fixed bottom area: guidance / inline scan feedback and
				// state-specific full-width touch actions (>= 44 DIP).
				if stage == scanStageReady || stage == scanStageStarting || stage == scanStageHandling {
					ui.Text(c, msg(c, "mobile.scan.guide", nil)).FontSize(14 * scale).
						TextColor(t.TextMuted).FillWidth().LineHeight(1.45)
					if invalid {
						ui.Text(c, msg(c, "mobile.scan.invalid", nil)).FontSize(14 * scale).
							TextColor(t.Danger).Role(ui.RoleAlert).FillWidth().LineHeight(1.45)
					}
					scanFullButton(c, "scan-cancel", msg(c, "common.cancel", nil), false, func() { m.closeServerScanner(); c.After(0) })
					return
				}

				switch stage {
				case scanStageDenied:
					scanFullButton(c, "scan-open-settings", msg(c, "mobile.scan.openSettings", nil), true, m.openScannerSystemSettings)
					ui.Row(c).FillWidth().Gap(clientui.Space8).Children(func() {
						retry := clientui.TouchButton(c, clientui.TouchButtonOptions{
							Key: "scan-retry", Label: msg(c, "mobile.scan.retry", nil),
						}).Grow(1)
						if retry.Clicked() {
							m.startScanPermissionFlow()
							c.After(0)
						}
						cancel := clientui.TouchButton(c, clientui.TouchButtonOptions{
							Key: "scan-cancel", Label: msg(c, "common.cancel", nil),
						}).Grow(1)
						if cancel.Clicked() {
							m.closeServerScanner()
							c.After(0)
						}
					})
				case scanStageUnsupported:
					scanFullButton(c, "scan-paste-link", msg(c, "settings.servers.addPaste", nil), true, func() { m.openPasteInsteadOfScan(); c.After(0) })
					scanFullButton(c, "scan-cancel", msg(c, "common.cancel", nil), false, func() { m.closeServerScanner(); c.After(0) })
				default:
					scanFullButton(c, "scan-cancel", msg(c, "common.cancel", nil), false, func() { m.closeServerScanner(); c.After(0) })
				}
			})
		})
	})
	if dismissed {
		m.closeServerScanner()
		c.After(0)
	}
}

func scanFullButton(c *ui.Context, key, label string, primary bool, onTap func()) {
	btn := clientui.TouchButton(c, clientui.TouchButtonOptions{
		Key: key, Label: label, Primary: primary,
	}).FillWidth()
	if btn.Clicked() {
		onTap()
	}
}

// scanViewfinderContent centers the viewfinder square inside its parent.
// The parent must give it 100% width and height as its sole child so the
// reticle center equals the camera preview center.
//
// designlint:allow raw-color: 相机取景框固定白色边框以在不同摄像头画面上保持清晰可见
func scanViewfinderContent(c *ui.Context) {
	ui.Box(c).Fill().Center().Children(func() {
		ui.Box(c.Key("scan-reticle")).Width(224).Height(224).Radius(12).
			Border(2, ui.RGB(255, 255, 255))
	})
}

// scanPreviewBody fills the preview container with the native camera view and
// hangs the viewfinder as a CHILD of ui.WebView: WebView has one child only,
// and children of a web view paint above its native surface (webview.go), so
// neither node splits the container height.
func scanPreviewBody(c *ui.Context, sess scannerSession, label string) {
	t := c.Theme()
	ui.Box(c.Key("scan-preview")).FillWidth().Grow(1).Radius(12).Background(t.Surface).Clip().Children(func() {
		if sess != nil {
			if src := sess.previewSource(); src != nil {
				wv := ui.WebView(c, src).Fill().Label(label)
				wv.Children(func() { scanViewfinderContent(c) })
				return
			}
		}
		ui.Box(c).Fill().Children(func() { scanViewfinderContent(c) })
	})
}

func scanStatusBody(c *ui.Context, stage, permErr string, scale float32) {
	t := c.Theme()
	ui.Scroll(c).Grow(1).FillWidth().Children(func() {
		ui.Column(c).FillWidth().Gap(clientui.Space12).Padding(clientui.Space16, clientui.Space8).Children(func() {
			switch stage {
			case scanStageDenied:
				ui.Text(c, msg(c, "mobile.scan.deniedTitle", nil)).FontSize(16 * scale).FontWeight(600).
					Role(ui.RoleHeading).Level(2)
				ui.Text(c, msg(c, "mobile.scan.deniedHint", nil)).FontSize(14 * scale).
					TextColor(t.TextMuted).FillWidth().LineHeight(1.5)
			case scanStageUnsupported:
				ui.Text(c, msg(c, "mobile.scan.unsupportedHint", nil)).FontSize(14 * scale).
					TextColor(t.TextMuted).FillWidth().LineHeight(1.5)
			default:
				hint := msg(c, "mobile.scan.checkingPermission", nil)
				ui.Row(c).Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
					ui.Spinner(c).Label(hint)
					ui.Text(c, hint).FontSize(14 * scale).TextColor(t.TextMuted)
				})
			}
			if permErr != "" {
				ui.Text(c, permErr).FontSize(13 * scale).TextColor(t.Danger).FillWidth().LineHeight(1.45)
			}
		})
	})
}
