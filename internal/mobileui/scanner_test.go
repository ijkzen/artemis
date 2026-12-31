package mobileui

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/tlsutil"
)

// fakeScannerSession stands in for one camera preview session.
type fakeScannerSession struct {
	mu     sync.Mutex
	closes int
}

func (s *fakeScannerSession) previewSource() ui.NativeWebView { return nil }

func (s *fakeScannerSession) close() {
	s.mu.Lock()
	s.closes++
	s.mu.Unlock()
}

func (s *fakeScannerSession) closedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closes
}

// fakeScannerBackend records every permission and camera call so tests can
// prove permission denial never starts a camera, stale workers cannot reopen
// one, and closing the scanner destroys its session exactly once.
type fakeScannerBackend struct {
	mu             sync.Mutex
	checkStatuses  []cameraPermStatus
	checkErr       error
	requestStatus  cameraPermStatus
	requestErr     error
	previewErr     error
	openSettingsFn func()

	previewBlock   chan struct{}
	previewStarted chan struct{}
	startReturned  chan struct{}

	checks   int
	requests int
	starts   int
	settings int
	sessions []*fakeScannerSession
	onCode   func(string)
}

func newFakeScannerBackend() *fakeScannerBackend {
	return &fakeScannerBackend{requestStatus: permGranted}
}

func (b *fakeScannerBackend) setChecks(sts ...cameraPermStatus) {
	b.mu.Lock()
	b.checkStatuses = append([]cameraPermStatus(nil), sts...)
	b.mu.Unlock()
}

func (b *fakeScannerBackend) checkPermission(context.Context) (cameraPermStatus, error) {
	b.mu.Lock()
	b.checks++
	st := permGranted
	if len(b.checkStatuses) > 0 {
		st = b.checkStatuses[0]
		b.checkStatuses = b.checkStatuses[1:]
	}
	err := b.checkErr
	b.mu.Unlock()
	return st, err
}

func (b *fakeScannerBackend) requestPermission(context.Context) (cameraPermStatus, error) {
	b.mu.Lock()
	b.requests++
	st := b.requestStatus
	err := b.requestErr
	b.mu.Unlock()
	return st, err
}

func (b *fakeScannerBackend) openSettings() error {
	b.mu.Lock()
	b.settings++
	fn := b.openSettingsFn
	b.mu.Unlock()
	if fn != nil {
		fn()
	}
	return nil
}

func (b *fakeScannerBackend) startPreview(_ *mygo.Window, onCode func(string)) (scannerSession, error) {
	b.mu.Lock()
	b.starts++
	block := b.previewBlock
	started := b.previewStarted
	returned := b.startReturned
	err := b.previewErr
	b.onCode = onCode
	b.mu.Unlock()

	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if block != nil {
		<-block
	}
	if returned != nil {
		defer func() {
			select {
			case returned <- struct{}{}:
			default:
			}
		}()
	}
	if err != nil {
		return nil, err
	}
	sess := &fakeScannerSession{}
	b.mu.Lock()
	b.sessions = append(b.sessions, sess)
	b.mu.Unlock()
	return sess, nil
}

func (b *fakeScannerBackend) counts() (checks, requests, starts, settings int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checks, b.requests, b.starts, b.settings
}

func (b *fakeScannerBackend) emit(text string) {
	b.mu.Lock()
	fn := b.onCode
	b.mu.Unlock()
	if fn != nil {
		fn(text)
	}
}

func (b *fakeScannerBackend) lastSession() *fakeScannerSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.sessions) == 0 {
		return nil
	}
	return b.sessions[len(b.sessions)-1]
}

func installFakeScanner(t *testing.T, m *Mobile, b *fakeScannerBackend) {
	t.Helper()
	m.mu.Lock()
	m.scannerBackend = b
	m.mu.Unlock()
	t.Cleanup(m.closeServerScanner)
}

func scanStageOf(m *Mobile) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.scanState
}

func scanIsOpen(m *Mobile) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.scanOpen
}

func pasteIsOpen(m *Mobile) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pasteOpen
}

func activeServerIDOf(m *Mobile) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeServerID
}

func tapTouchControl(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	var info ui.AccessInfo
	ok := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, candidate := range tt.AccessAll() {
			if candidate.Name == label && (candidate.Role == ui.RoleButton || candidate.Role == ui.RoleMenuButton) &&
				candidate.Bounds.W >= 44 && candidate.Bounds.H >= 44 {
				info, ok = candidate, true
				break
			}
		}
		if ok {
			break
		}
		// Pump frames on the test clock so sheet entrance/spring layout settles
		// before asserting the resting >=44x44 touch target size (a mid-animation
		// frame legitimately measures height < 44).
		tt.Advance(50 * time.Millisecond)
		tt.Frame()
	}
	if !ok {
		t.Fatalf("touch control %q missing or smaller than 44x44: %q", label, tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
}

// The project home bar's More menu trigger is a 44x44 touch target whose
// popover menu offers "Scan" in English and "扫码" in Chinese.
func TestMobileHomeBarMoreMenuOffersScanInEnglishAndChinese(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	tt := h.tt
	b := newFakeScannerBackend()
	installFakeScanner(t, h.m, b)

	more, ok := tt.AccessByRole(ui.RoleMenuButton, "More")
	if !ok || more.Bounds.W < 44 || more.Bounds.H < 44 {
		t.Fatalf("home More button missing or under 44pt: %+v ok=%v", more, ok)
	}
	for _, label := range []string{"Switch server", "Add project"} {
		if _, ok := tt.AccessByRole(ui.RoleButton, label); ok {
			t.Errorf("%s icon button should live inside the More menu, not on the bar", label)
		}
	}

	tapTouchControl(t, tt, "More")
	if err := tt.Click("Scan"); err != nil {
		t.Fatalf("choose Scan menu item: %v", err)
	}
	awaitMobile(t, tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageReady }, "scanner ready after menu Scan")
	if !scanIsOpen(h.m) {
		t.Fatal("Scan menu item did not open scanner")
	}
	tapTouchControl(t, tt, "Cancel")
	settleMobileSheet(tt)

	tt.SetLocale("zh-Hans")
	tt.Frame()
	tapTouchControl(t, tt, "更多")
	if _, ok := tt.Access("扫码"); !ok {
		t.Fatalf("Chinese More menu lacks 扫码 item: %q", tt.Texts())
	}
	tt.SetLocale("en")
	tt.Frame()
}

// Permission gating comes before camera creation: Granted starts preview once,
// NotDetermined asks and starts only when granted, Denied never starts a
// camera and offers settings/retry/cancel, and backgrounding pauses capture.
func TestMobileScannerPermissionStatesAndLifecycle(t *testing.T) {
	t.Run("granted starts preview and Cancel destroys it", func(t *testing.T) {
		h := newMobileHarness(t)
		h.openWorkspacesPage()
		b := newFakeScannerBackend()
		b.setChecks(permGranted)
		installFakeScanner(t, h.m, b)

		h.m.openServerScanner()
		awaitMobile(t, h.tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageReady }, "ready preview")
		settleMobileSheet(h.tt)
		if _, _, starts, _ := b.counts(); starts != 1 {
			t.Fatalf("startPreview calls = %d, want 1", starts)
		}
		sess := b.lastSession()
		tapTouchControl(t, h.tt, "Cancel")
		settleMobileSheet(h.tt)
		if scanIsOpen(h.m) || sess.closedCount() != 1 {
			t.Errorf("after Cancel: open=%v session closes=%d, want closed and 1 close", scanIsOpen(h.m), sess.closedCount())
		}
	})

	t.Run("not determined requests then starts on grant", func(t *testing.T) {
		h := newMobileHarness(t)
		h.openWorkspacesPage()
		b := newFakeScannerBackend()
		b.setChecks(permNotDetermined)
		b.requestStatus = permGranted
		installFakeScanner(t, h.m, b)

		h.m.openServerScanner()
		awaitMobile(t, h.tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageReady }, "ready after permission request")
		checks, requests, starts, _ := b.counts()
		if checks != 1 || requests != 1 || starts != 1 {
			t.Errorf("permission counts checks=%d requests=%d starts=%d, want 1 each", checks, requests, starts)
		}
	})

	t.Run("denied blocks camera and resumes after settings grant", func(t *testing.T) {
		h := newMobileHarness(t)
		h.openWorkspacesPage()
		b := newFakeScannerBackend()
		b.setChecks(permDenied, permDenied)
		installFakeScanner(t, h.m, b)

		h.m.openServerScanner()
		awaitMobile(t, h.tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageDenied }, "denied stage")
		settleMobileSheet(h.tt)
		if _, _, starts, _ := b.counts(); starts != 0 {
			t.Fatalf("denied permission started camera %d times", starts)
		}
		if !strings.Contains(strings.Join(h.tt.Texts(), " "), "Camera access is off") {
			t.Errorf("denied explanation missing: %q", h.tt.Texts())
		}

		// Retry while still denied asks permission again without starting camera.
		tapTouchControl(t, h.tt, "Check again")
		awaitMobile(t, h.tt, func(*ui.Tester) bool {
			checks, _, _, _ := b.counts()
			return checks == 2 && scanStageOf(h.m) == scanStageDenied
		}, "second permission check after retry")

		// User taps Open settings, grants in Settings, then returns: onAppActive resumes.
		tapTouchControl(t, h.tt, "Open settings")
		awaitMobile(t, h.tt, func(*ui.Tester) bool { _, _, _, s := b.counts(); return s == 1 }, "Open settings call")
		b.setChecks(permGranted)
		h.m.onAppInactive()
		h.m.onAppActive()
		awaitMobile(t, h.tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageReady }, "auto resume after settings grant")

		// Backgrounding stops the active camera; foregrounding starts a fresh one.
		sess1 := b.lastSession()
		h.m.onAppInactive()
		if sess1.closedCount() != 1 || scanStageOf(h.m) != scanStagePaused {
			t.Fatalf("backgrounding did not stop camera: closes=%d stage=%s", sess1.closedCount(), scanStageOf(h.m))
		}
		h.m.onAppActive()
		awaitMobile(t, h.tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageReady }, "foreground restart")
		_, _, starts, _ := b.counts()
		if starts != 2 || b.lastSession() == sess1 {
			t.Errorf("foreground did not start a new preview session: starts=%d", starts)
		}
	})

	t.Run("production backend on desktop falls back cleanly without hardware", func(t *testing.T) {
		h := newMobileHarness(t)
		h.openWorkspacesPage()
		// Leave the real defaultScannerBackend installed: on darwin it reports
		// unsupported from its build-tagged permission path without AVFoundation.
		h.m.openServerScanner()
		awaitMobile(t, h.tt, func(tt *ui.Tester) bool {
			for _, a := range tt.AccessAll() {
				if a.Role == ui.RoleButton && a.Name == "Paste a pairing link" && a.Bounds.W > 0 {
					return true
				}
			}
			return false
		}, "desktop unsupported paste-link button rendered")
		tapTouchControl(t, h.tt, "Paste a pairing link")
		awaitMobile(t, h.tt, func(*ui.Tester) bool {
			h.m.mu.Lock()
			defer h.m.mu.Unlock()
			return !h.m.scanOpen && h.m.pasteOpen && h.m.pasteStage == ""
		}, "paste sheet opened from unsupported fallback")
		h.tt.Frame()
		if _, ok := h.tt.AccessByRole(ui.RoleTextField, "Pair from a link"); !ok {
			t.Fatalf("editable paste link field missing after fallback: %q", h.tt.Texts())
		}
		h.m.resetPaste()
		h.tt.Frame()
	})

	t.Run("camera start returning ErrUnsupported lands on paste fallback", func(t *testing.T) {
		h := newMobileHarness(t)
		h.openWorkspacesPage()
		b := newFakeScannerBackend()
		b.setChecks(permGranted)
		b.previewErr = errors.ErrUnsupported
		installFakeScanner(t, h.m, b)

		h.m.openServerScanner()
		awaitMobile(t, h.tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageUnsupported }, "unsupported camera start")
		tapTouchControl(t, h.tt, "Cancel")
		if scanIsOpen(h.m) {
			t.Error("Cancel on unsupported state did not close scanner")
		}
	})
}

// A worker whose preview creation finishes AFTER the scanner closed (or was
// superseded) must close its freshly returned session and never reopen UI.
func TestMobileScannerStalePreviewWorkerCannotResurrectCamera(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	b := newFakeScannerBackend()
	b.setChecks(permGranted)
	b.previewBlock = make(chan struct{})
	b.previewStarted = make(chan struct{}, 1)
	b.startReturned = make(chan struct{}, 1)
	installFakeScanner(t, h.m, b)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(b.previewBlock) }) }
	t.Cleanup(release)

	h.m.openServerScanner()
	select {
	case <-b.previewStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("startPreview never entered")
	}

	// Close scanner while camera start is still in flight, then release worker.
	h.m.closeServerScanner()
	release()
	select {
	case <-b.startReturned:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked startPreview never returned")
	}
	awaitMobile(t, h.tt, func(*ui.Tester) bool { return b.lastSession() != nil && b.lastSession().closedCount() == 1 }, "late session closed")
	h.tt.Frame()
	if scanIsOpen(h.m) {
		t.Fatal("stale startPreview result reopened scanner")
	}
}

// Esc closes the scanner overlay and stops its camera session.
func TestMobileScannerEscapeClosesOverlay(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	b := newFakeScannerBackend()
	installFakeScanner(t, h.m, b)

	h.m.openServerScanner()
	awaitMobile(t, h.tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageReady }, "ready for escape")
	sess := b.lastSession()
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if scanIsOpen(h.m) || sess.closedCount() != 1 {
		t.Errorf("Escape close: open=%v closes=%d, want false and 1", scanIsOpen(h.m), sess.closedCount())
	}
}

// newLoopbackPairServer runs a real TLS 1.3 server with its own certificate
// so ProbePairIdentity and ClaimPair verify its exact pinned SHA-256
// fingerprint over HTTPS, with /meta and /pair/claim scripted on wireServer.
func newLoopbackPairServer(t *testing.T) (endpoint, fingerprint string, pairFake *wireServer, code string) {
	t.Helper()
	identity, err := tlsutil.LoadOrCreate(t.TempDir(), []string{"127.0.0.1", "localhost"})
	if err != nil {
		t.Fatalf("tlsutil.LoadOrCreate: %v", err)
	}
	fingerprint = identity.Fingerprint()
	pairFake = newWireServer()
	ts := httptest.NewUnstartedServer(pairFake)
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{identity.Certificate}}
	ts.StartTLS()
	t.Cleanup(ts.Close)
	endpoint = ts.URL

	codeBytes := make([]byte, 32)
	for i := range codeBytes {
		codeBytes[i] = byte((i*13 + 7) % 256)
	}
	code = base64.RawURLEncoding.EncodeToString(codeBytes)
	metaBody := `{"protocolVersion":"1.0.0","minClientVersion":"0.1.0","eventSchemaVersion":1,` +
		`"capabilities":["pairing"],"serverVersion":"pair-probe-9.9.9","fingerprint":"` + fingerprint + `"}`
	pairFake.setRoute("GET", "/meta", 200, metaBody)
	claimBody, err := json.Marshal(map[string]any{
		"device": map[string]any{"id": "dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc", "name": "Scan Phone", "createdAt": 5},
		"token":  "scan-issued-device-token-123",
		"server": map[string]any{
			"endpoint": endpoint, "protocolVersion": "1.0.0",
			"serverVersion": "pair-probe-9.9.9", "fingerprint": fingerprint,
		},
		"link": map[string]any{"kind": "direct", "endpoint": endpoint},
	})
	if err != nil {
		t.Fatalf("marshal claim fixture: %v", err)
	}
	pairFake.setRoute("POST", "/api/v1/pair/claim", 200, string(claimBody))
	return endpoint, fingerprint, pairFake, code
}

// Scanning an invalid QR keeps the scanner open with an inline alert and no
// claim; scanning a valid artemis://pair QR stops the camera, opens the probe
// confirmation sheet, and sends NO claim until the user taps Pair. Confirming
// claims over pinned TLS, stores token in secrets, and saves the server entry.
func TestMobileScannerValidLinkProbeConfirmAndClaimOverPinnedTLS(t *testing.T) {
	endpoint, fingerprint, pairFake, code := newLoopbackPairServer(t)
	link, err := clientkit.FormatPairLink(clientkit.PairingPayload{
		Version:       clientkit.PairLinkVersion,
		Endpoint:      endpoint,
		Code:          code,
		Fingerprint:   fingerprint,
		ProtocolMajor: 1,
		ServerName:    "Scanned Build Box",
	})
	if err != nil {
		t.Fatalf("FormatPairLink: %v", err)
	}

	h := newMobileHarness(t)
	h.openWorkspacesPage()
	b := newFakeScannerBackend()
	installFakeScanner(t, h.m, b)

	// Open from the actual home More menu item, not by calling internals.
	tapTouchControl(t, h.tt, "More")
	if err := h.tt.Click("Scan"); err != nil {
		t.Fatalf("click Scan menu item: %v", err)
	}
	awaitMobile(t, h.tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageReady }, "scanner ready from home menu")

	// Invalid QR: stays in scanner, camera stays on, inline alert shown.
	b.emit("https://example.com/not-a-pair-qr")
	h.tt.Frame()
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool {
		return strings.Contains(strings.Join(tt.Texts(), " "), "not an Artemis pairing QR code")
	}, "invalid QR hint")
	if !scanIsOpen(h.m) || b.lastSession().closedCount() != 0 {
		t.Fatal("invalid QR closed scanner or stopped camera")
	}
	if pairFake.postHits("/claim") != 0 {
		t.Fatal("invalid QR triggered a claim")
	}

	// Valid QR twice (duplicate frame callback): handled exactly once.
	b.emit("  " + link + "  ")
	b.emit(link)
	awaitMobile(t, h.tt, func(*ui.Tester) bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return !h.m.scanOpen && h.m.pasteOpen && h.m.pasteStage == "ready"
	}, "probe reaches ready confirmation after scan")
	settleMobileSheet(h.tt)
	h.tt.Frame()

	if sess := b.lastSession(); sess.closedCount() != 1 {
		t.Errorf("camera session closed %d times after valid scan, want 1", sess.closedCount())
	}
	if pairFake.getHits("/meta") == 0 {
		t.Error("probe never requested /meta from the pinned server")
	}
	if pairFake.postHits("/claim") != 0 {
		t.Fatalf("scan claimed before user confirmed: %d claims", pairFake.postHits("/claim"))
	}
	if !strings.Contains(strings.Join(h.tt.Texts(), " "), "pair-probe-9.9.9") {
		t.Errorf("confirm sheet does not show probed server version: %q", h.tt.Texts())
	}
	// Scanned secret code never leaks onto screen text.
	for _, s := range h.tt.Texts() {
		if strings.Contains(s, code) {
			t.Errorf("pairing code plaintext rendered on screen: %q", s)
		}
	}

	tapTouchControl(t, h.tt, "Pair")
	// pasteStage flips to "done" on the worker's inline onMain without pumping
	// a frame, so also require the rendered tree to show Close before tapping it.
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool {
		h.m.mu.Lock()
		stage := h.m.pasteStage
		h.m.mu.Unlock()
		if stage != "done" {
			return false
		}
		_, ok := tt.AccessByRole(ui.RoleButton, "Close")
		return ok
	}, "claim completes into done stage")

	if pairFake.postHits("/claim") != 1 {
		t.Errorf("claim requests = %d, want exactly 1", pairFake.postHits("/claim"))
	}
	entry, ok := h.m.registry.Get(fingerprint)
	if !ok || entry.Name != "Scanned Build Box" || entry.Link != clientcore.LinkDirect || entry.Pin != fingerprint {
		t.Errorf("registry entry after scanned pairing = %+v ok=%v", entry, ok)
	}
	tok, ok := h.m.secrets().Get(fingerprint)
	if !ok || tok != "scan-issued-device-token-123" {
		t.Errorf("secrets token stored = %q ok=%v, want issued token", tok, ok)
	}
	// Existing active server is not stolen by adding a second server.
	if got := activeServerIDOf(h.m); got != "wire" {
		t.Errorf("activeServerID changed to %q; want existing wire kept", got)
	}
	tapTouchControl(t, h.tt, "Close")
	if pasteIsOpen(h.m) {
		t.Error("Close on done paste sheet did not close it")
	}
}

// A relay pairing QR carries RelayURL/RelayID: the scanner hands it to the
// same confirmation pipeline as a relay payload without losing relay fields.
func TestMobileScannerRelayPayloadPreservesRelayFields(t *testing.T) {
	link, err := clientkit.FormatPairLink(clientkit.PairingPayload{
		Version:       clientkit.PairLinkVersion,
		Endpoint:      "https://build.example.test:8443",
		Code:          strings.Repeat("Z", 43),
		Fingerprint:   "sha256:" + strings.Repeat("ab", 32),
		ProtocolMajor: 1,
		ServerName:    "Relay Box",
		RelayURL:      "wss://127.0.0.1:1",
		RelayID:       "rly_ABCDEFGHIJKLMNOPQRSTUV",
	})
	if err != nil {
		t.Fatalf("FormatPairLink relay: %v", err)
	}

	h := newMobileHarness(t)
	h.openWorkspacesPage()
	b := newFakeScannerBackend()
	installFakeScanner(t, h.m, b)

	h.m.openServerScanner()
	awaitMobile(t, h.tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageReady }, "scanner ready")
	sess := b.lastSession()
	b.emit(link)

	// Handoff is synchronous before the background probe runs.
	m_lock_paste := func() (bool, string, string) {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return h.m.pasteOpen, h.m.pastePayload.RelayURL, h.m.pastePayload.RelayID
	}
	pasteOpen, relayURL, relayID := m_lock_paste()
	if !pasteOpen || scanIsOpen(h.m) || sess.closedCount() != 1 {
		t.Errorf("relay scan handoff: pasteOpen=%v scanOpen=%v session closes=%d", pasteOpen, scanIsOpen(h.m), sess.closedCount())
	}
	if relayURL != "wss://127.0.0.1:1" || relayID != "rly_ABCDEFGHIJKLMNOPQRSTUV" {
		t.Errorf("relay fields lost in handoff: url=%q id=%q", relayURL, relayID)
	}
	h.m.resetPaste()
	h.tt.Frame()
}

// The viewfinder reticle is painted as a centered white square INSIDE the
// camera preview region (between the header row bottom and guide text top),
// never pushed into a second flow half below the native preview. Guards the
// regression where two Fill() siblings split the preview container's height.
func TestMobileScannerReticleIsCenteredInsidePreviewRegion(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	h.m.mu.Lock()
	h.m.prefs.Appearance = appearanceDark
	h.m.mu.Unlock()

	b := newFakeScannerBackend()
	b.setChecks(permGranted)
	installFakeScanner(t, h.m, b)
	h.m.openServerScanner()
	awaitMobile(t, h.tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageReady }, "scanner ready for reticle geometry")
	auditSettle(h.tt, auditMotionPrefs)

	dialog, ok := h.tt.AccessByRole(ui.RoleDialog, "Scan QR code")
	if !ok {
		t.Fatal("scanner dialog missing")
	}
	guideText := "Point the camera at the pairing QR code on the other device's screen."
	guideInfo, ok := h.tt.Access(guideText)
	if !ok {
		t.Fatalf("scanner guide text %q missing: %q", guideText, h.tt.Texts())
	}

	// Header row is MinHeight(56) below the top-inset panel edge, and the
	// content column uses symmetric Space12 gaps above and below preview.
	headerRowBottom := dialog.Bounds.Y + 56
	guideTop := guideInfo.Bounds.Y
	wantCX := dialog.Bounds.X + dialog.Bounds.W/2
	wantCY := (headerRowBottom + guideTop) / 2

	img := h.tt.Image()
	// Top and bottom horizontal borders each hold ~224 pure-white pixels in
	// one row; text glyph rows never reach 80 white pixels per row.
	var topRows []int
	rowSpan := func(y int) (int, int, int) {
		minX, maxX, cnt := int(dialog.Bounds.X+dialog.Bounds.W), 0, 0
		for x := int(dialog.Bounds.X); x < int(dialog.Bounds.X+dialog.Bounds.W); x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			if r > 64000 && g > 64000 && bl > 64000 {
				cnt++
				if x < minX {
					minX = x
				}
				if x > maxX {
					maxX = x
				}
			}
		}
		return minX, maxX, cnt
	}
	for y := int(dialog.Bounds.Y + 56); y < int(guideTop); y++ {
		_, _, cnt := rowSpan(y)
		if cnt >= 80 {
			topRows = append(topRows, y)
		}
	}
	if len(topRows) < 4 || len(topRows) > 24 {
		t.Fatalf("horizontal reticle border rows = %d, want top and bottom border rows", len(topRows))
	}
	minY, maxY := topRows[0], topRows[len(topRows)-1]
	// Vertical side borders inside [minY, maxY] give exact outer left/right.
	outerMinX, outerMaxX := int(dialog.Bounds.X+dialog.Bounds.W), 0
	for y := minY; y <= maxY; y++ {
		mn, mx, cnt := rowSpan(y)
		if cnt > 0 {
			if mn < outerMinX {
				outerMinX = mn
			}
			if mx > outerMaxX {
				outerMaxX = mx
			}
		}
	}
	gotCX := float64(outerMinX+outerMaxX) / 2
	gotCY := float64(minY+maxY) / 2
	w := float64(outerMaxX - outerMinX)
	hgt := float64(maxY - minY)
	if math.Abs(w-224) > 3 || math.Abs(hgt-224) > 3 {
		t.Errorf("reticle size = %.0fx%.0f px, want ~224x224 square", w, hgt)
	}
	if math.Abs(gotCX-float64(wantCX)) > 2 || math.Abs(gotCY-float64(wantCY)) > 2 {
		t.Errorf("reticle center (%.1f, %.1f) != preview region center (%.1f, %.1f)", gotCX, gotCY, wantCX, wantCY)
	}
}
