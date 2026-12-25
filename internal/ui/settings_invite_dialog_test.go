package ui

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientkit"
)

// inviteFixturePairLink builds a canonical version 3 pair link exactly like
// the daemon's pairLink mint (HTTPS endpoint with explicit port, 32-byte
// base64url code, sha256 fingerprint, serverName, and relay fields for the
// relay flavor), so QR and TextInput fixtures mirror real server output.
func inviteFixturePairLink(t *testing.T, relay bool) (link, code string) {
	t.Helper()
	codeBytes := make([]byte, 32)
	for i := range codeBytes {
		codeBytes[i] = byte((i*37 + 11) % 256)
	}
	code = base64.RawURLEncoding.EncodeToString(codeBytes)
	if len(code) != 43 {
		t.Fatalf("fixture code length = %d, want 43", len(code))
	}
	p := clientkit.PairingPayload{
		Version:       clientkit.PairLinkVersion,
		Endpoint:      "https://build.example.test:8443",
		Code:          code,
		Fingerprint:   serversTestFingerA,
		ProtocolMajor: 1,
		ServerName:    "IJKZENs-MacBook-Pro",
	}
	if relay {
		p.RelayURL = "wss://relay.ijkzen.cn"
		p.RelayID = "rly_ABCDEFGHIJKLMNOPQRSTUV"
	}
	link, err := clientkit.FormatPairLink(p)
	if err != nil {
		t.Fatalf("FormatPairLink: %v", err)
	}
	return link, code
}

// pairGrantJSONBody mirrors the PairingGrant wire response of POST /api/v1/pair.
func pairGrantJSONBody(t *testing.T, link, code, kind string) string {
	t.Helper()
	linkKind := kind
	if linkKind == "" {
		linkKind = "direct"
	}
	endpoint := "https://build.example.test:8443"
	b, err := json.Marshal(map[string]any{
		"code":      code,
		"expiresAt": time.Now().Add(5 * time.Minute).UnixMilli(),
		"server": map[string]any{
			"endpoint":        endpoint,
			"protocolVersion": "1.0.0",
			"serverVersion":   "0.1.0",
			"fingerprint":     serversTestFingerA,
		},
		"link":     map[string]any{"kind": linkKind, "endpoint": endpoint},
		"pairLink": link,
	})
	if err != nil {
		t.Fatalf("marshal pair grant fixture: %v", err)
	}
	return string(b)
}

func openInviteDialogMenu(t *testing.T, tt *ui.Tester, item string) {
	t.Helper()
	if err := tt.Click("Invite a device"); err != nil {
		t.Fatalf("open Invite a device menu: %v", err)
	}
	tt.Frame()
	if err := tt.Click(item); err != nil {
		t.Fatalf("choose invite menu item %q: %v", item, err)
	}
	tt.Frame()
}

func awaitInviteReady(t *testing.T, tt *ui.Tester) {
	t.Helper()
	awaitSettings(t, tt, func() bool {
		_, linkOK := tt.AccessByRole(ui.RoleTextField, "Pairing link")
		_, codeOK := tt.AccessByRole(ui.RoleTextField, "Pairing code")
		return linkOK && codeOK
	}, "invite dialog read-only fields")
	tt.Advance(400 * time.Millisecond)
	tt.Frame()
}

func invitePanel(t *testing.T, tt *ui.Tester) ui.AccessInfo {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleDialog, "Invite a device")
	if !ok {
		t.Fatalf("invite dialog panel missing: %+v", tt.AccessAll())
	}
	return info
}

// actionButtonsInside returns non-zero-bounds buttons whose centers fall
// inside the panel rectangle.
func actionButtonsInside(tt *ui.Tester, panel ui.AccessInfo) []ui.AccessInfo {
	var out []ui.AccessInfo
	for _, info := range tt.AccessAll() {
		if info.Role != ui.RoleButton || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
			continue
		}
		cx := info.Bounds.X + info.Bounds.W/2
		cy := info.Bounds.Y + info.Bounds.H/2
		if cx > panel.Bounds.X && cx < panel.Bounds.X+panel.Bounds.W &&
			cy > panel.Bounds.Y && cy < panel.Bounds.Y+panel.Bounds.H {
			out = append(out, info)
		}
	}
	return out
}

func greenIconPixels(img *image.RGBA, b ui.Rect) int {
	count := 0
	for y := int(b.Y); y < int(b.Y+b.H); y++ {
		for x := int(b.X); x < int(b.X+b.W); x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			if g > r+3000 && g > bl+3000 {
				count++
			}
		}
	}
	return count
}

// A minted direct invite renders the QR of the pair link on top, two read-only
// inputs below, and exactly two 28x28 icon copy buttons on the inputs' outside
// right — with no Close button anywhere, no header X, and typing cannot alter
// the read-only values.
func TestInviteDialogQRReadOnlyFieldsAndNoCloseButtons(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	h.d.setAppearance("light")
	link, code := inviteFixturePairLink(t, false)
	h.fake.setRoute("POST", "/api/v1/pair", 200, pairGrantJSONBody(t, link, code, "direct"))

	openInviteDialogMenu(t, tt, "Direct")
	awaitInviteReady(t, tt)

	if hits := h.fake.postHits("/pair"); hits != 1 {
		t.Fatalf("POST /pair hits = %d, want 1", hits)
	}
	if body := h.fake.lastPost("/pair"); !strings.Contains(body, `"link":"direct"`) {
		t.Errorf("invite mint body = %s, want link direct", body)
	}

	panel := invitePanel(t, tt)
	if math.Abs(float64(panel.Bounds.W-440)) > 1 {
		t.Errorf("invite dialog width = %.1f, want 440", panel.Bounds.W)
	}
	buttons := actionButtonsInside(tt, panel)
	if len(buttons) != 2 {
		t.Fatalf("ready invite dialog must have exactly 2 buttons (the copy icons), got %d: %+v", len(buttons), buttons)
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Close"); ok {
		t.Error("invite dialog must not contain a Close button")
	}

	urlIn, ok := tt.AccessByRole(ui.RoleTextField, "Pairing link")
	if !ok || !urlIn.ReadOnly || urlIn.Value != link {
		t.Fatalf("pair link input must be read-only and hold full pair link: %+v ok=%v", urlIn, ok)
	}
	codeIn, ok := tt.AccessByRole(ui.RoleTextField, "Pairing code")
	if !ok || !codeIn.ReadOnly || codeIn.Value != code {
		t.Fatalf("pair code input must be read-only and hold code: %+v ok=%v", codeIn, ok)
	}
	if codeIn.Bounds.Y <= urlIn.Bounds.Y {
		t.Errorf("pair code field should sit below pair link field: link Y=%.1f code Y=%.1f", urlIn.Bounds.Y, codeIn.Bounds.Y)
	}

	copyLink, ok := tt.AccessByRole(ui.RoleButton, "Copy link")
	if !ok {
		t.Fatal("Copy link icon button missing")
	}
	copyCode, ok := tt.AccessByRole(ui.RoleButton, "Copy code")
	if !ok {
		t.Fatal("Copy code icon button missing")
	}
	for _, pair := range [][2]ui.AccessInfo{{urlIn, copyLink}, {codeIn, copyCode}} {
		in, btn := pair[0], pair[1]
		if btn.Bounds.W != 28 || btn.Bounds.H != 28 {
			t.Errorf("copy button %q size = %.1fx%.1f, want 28x28", btn.Name, btn.Bounds.W, btn.Bounds.H)
		}
		gap := btn.Bounds.X - (in.Bounds.X + in.Bounds.W)
		if gap < 7 || gap > 9 {
			t.Errorf("copy button %q horizontal gap from input = %.2f, want 8", btn.Name, gap)
		}
		inMid := in.Bounds.Y + in.Bounds.H/2
		btnMid := btn.Bounds.Y + btn.Bounds.H/2
		if math.Abs(float64(inMid-btnMid)) > 1 {
			t.Errorf("copy button %q not vertically centered with input: %.1f vs %.1f", btn.Name, btnMid, inMid)
		}
	}

	// QR image sits above the first input and is square on screen.
	qr, ok := tt.AccessByRole(ui.RoleImage, "Pairing QR code")
	if !ok || qr.Bounds.W <= 0 || math.Abs(float64(qr.Bounds.W-qr.Bounds.H)) > 1 {
		t.Fatalf("QR image missing or not square: %+v ok=%v", qr, ok)
	}
	if qr.Bounds.Y+qr.Bounds.H > urlIn.Bounds.Y {
		t.Errorf("QR must sit above pairing link field: qr bottom %.1f, input top %.1f", qr.Bounds.Y+qr.Bounds.H, urlIn.Bounds.Y)
	}
	// Horizontal centering is a hard contract: QR center X must equal the
	// dialog panel center X (symmetric 8-DIP padding keeps card center == QR center).
	panelMidX := panel.Bounds.X + panel.Bounds.W/2
	qrMidX := qr.Bounds.X + qr.Bounds.W/2
	if math.Abs(float64(qrMidX-panelMidX)) > 1 {
		t.Errorf("QR is not horizontally centered in dialog: qr center X=%.1f, panel center X=%.1f (off by %.1f)", qrMidX, panelMidX, qrMidX-panelMidX)
	}

	// Pixel proof: outer quiet zone is pure white and interior has both black
	// modules and white modules painted on screen.
	img := tt.Image()
	qx, qy := int(qr.Bounds.X), int(qr.Bounds.Y)
	qw, qh := int(qr.Bounds.W), int(qr.Bounds.H)
	blackCount, whiteCount := 0, 0
	for y := qy; y < qy+qh; y++ {
		for x := qx; x < qx+qw; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if r < 1000 && g < 1000 && b < 1000 {
				blackCount++
			} else if r > 64000 && g > 64000 && b > 64000 {
				whiteCount++
			}
		}
	}
	if blackCount < 500 || whiteCount < 500 {
		t.Errorf("QR painted pixels: black=%d white=%d, want both substantial", blackCount, whiteCount)
	}
	for x := qx + 1; x < qx+qw-1; x += 3 {
		r, g, b, _ := img.At(x, qy+2).RGBA()
		if r < 64000 || g < 64000 || b < 64000 {
			t.Fatalf("top quiet zone row must be pure white, got pixel %d (%d,%d,%d)", x, r, g, b)
		}
	}

	// Default horizontal view starts at the LEFT BEGINNING of the pair link.
	// Self-referencing pixel contract on this very input (same theme, size,
	// font and focus border outside the crop): initial view == the view after
	// Home (caret=0, scrollX=0), and != the view after End (caret=end).
	cropInner := func(img *image.RGBA, ox, oy float32) []byte {
		var out []byte
		for y := int(oy) + 4; y < int(oy+urlIn.Bounds.H)-4; y++ {
			for x := int(ox) + 8; x < int(ox)+120; x++ {
				r, g, b, a := img.At(x, y).RGBA()
				out = append(out, byte(r>>8), byte(g>>8), byte(b>>8), byte(a>>8))
			}
		}
		return out
	}
	tt.Frame()
	initialCrop := cropInner(tt.Image(), urlIn.Bounds.X, urlIn.Bounds.Y)

	// ReadOnly editor consumes Shift+End / Shift+Home to move the selection
	// caret to end / start (plain End/Home fall through to outer scrollers).
	// Ending with Shift+Home collapses selection back to [0,0], so the pixels
	// must equal the untouched initial view byte for byte.
	if !urlIn.Focused {
		t.Error("pair link input expected focused by modal scope in test")
	}
	tt.Key(ui.Shift, ui.KeyEnd)
	tt.Frame()
	tt.Frame()
	endCrop := cropInner(tt.Image(), urlIn.Bounds.X, urlIn.Bounds.Y)
	if bytes.Equal(initialCrop, endCrop) {
		t.Error("initial view already matches Shift+End tail view: link did not open scrolled to left start")
	}

	tt.Key(ui.Shift, ui.KeyHome)
	tt.Frame()
	tt.Frame()
	homeCrop := cropInner(tt.Image(), urlIn.Bounds.X, urlIn.Bounds.Y)
	if !bytes.Equal(homeCrop, initialCrop) {
		t.Error("initial link view != left-start view after Shift+Home: initial view is not at the left beginning")
	}

	// Focusing and typing cannot change a read-only input's value.
	tt.ClickAt(urlIn.Bounds.X+40, urlIn.Bounds.Y+urlIn.Bounds.H/2)
	tt.Frame()
	tt.Type("GARBAGE")
	tt.Frame()
	afterURL, _ := tt.AccessByRole(ui.RoleTextField, "Pairing link")
	if afterURL.Value != link || afterURL.ReadOnly == false {
		t.Errorf("typing changed read-only link input: %q", afterURL.Value)
	}
}

// Both copy icon buttons write their respective value to the clipboard, show
// the transient green check confirmation without closing the dialog, and
// surface an inline alert when the clipboard write fails.
func TestInviteDialogCopyIconsFeedbackAndFailure(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	link, code := inviteFixturePairLink(t, false)
	h.fake.setRoute("POST", "/api/v1/pair", 200, pairGrantJSONBody(t, link, code, "direct"))
	openInviteDialogMenu(t, tt, "Direct")
	awaitInviteReady(t, tt)

	copyLink, ok := tt.AccessByRole(ui.RoleButton, "Copy link")
	if !ok {
		t.Fatal("Copy link button missing")
	}
	greenBefore := greenIconPixels(tt.Image(), copyLink.Bounds)
	tt.ClickAt(copyLink.Bounds.X+copyLink.Bounds.W/2, copyLink.Bounds.Y+copyLink.Bounds.H/2)
	awaitSettings(t, tt, func() bool { return tt.Clipboard() == link }, "pair link copied to clipboard")
	tt.Frame()
	if !h.d.inviteOpen {
		t.Fatal("clicking copy icon closed the invite dialog")
	}
	copyLinkAfter, ok := tt.AccessByRole(ui.RoleButton, "Copy link")
	if !ok {
		t.Fatal("Copy link accessible name changed after copy")
	}
	greenAfter := greenIconPixels(tt.Image(), copyLinkAfter.Bounds)
	if greenAfter <= greenBefore {
		t.Errorf("expected green check icon pixels after copy: before=%d after=%d", greenBefore, greenAfter)
	}

	if err := tt.Click("Copy code"); err != nil {
		t.Fatalf("click Copy code: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.Clipboard() == code }, "pair code copied to clipboard")
	tt.Frame()

	// Two seconds later both buttons leave the check state.
	tt.Advance(2500 * time.Millisecond)
	tt.Frame()
	copyLinkReset, _ := tt.AccessByRole(ui.RoleButton, "Copy link")
	greenReset := greenIconPixels(tt.Image(), copyLinkReset.Bounds)
	if greenReset > greenBefore+2 {
		t.Errorf("copy icon did not revert to Copy after timeout: reset=%d baseline=%d", greenReset, greenBefore)
	}

	// Clipboard failure surfaces an inline alert and never leaves a check.
	tt.FailClipboard(errors.New("simulated clipboard refusal"))
	if err := tt.Click("Copy link"); err != nil {
		t.Fatalf("click Copy link for failure: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Copy failed") }, "clipboard failure alert")
	tt.Frame()
	// headless refuses to overwrite the clipboard on failure: it still holds code.
	if got := tt.Clipboard(); got != code {
		t.Errorf("failed clipboard write altered clipboard: got %q, want code %q", got, code)
	}
	h.d.mu.Lock()
	errRecorded := h.d.inviteCopyErr != ""
	linkAtZero := h.d.inviteCopyLinkAt.IsZero()
	h.d.mu.Unlock()
	if !errRecorded || !linkAtZero {
		t.Errorf("failed copy state: errRecorded=%v linkAtZero=%v", errRecorded, linkAtZero)
	}
}

// Clicking inside the dialog or its copy buttons never dismisses it; clicking
// the backdrop outside it or pressing Escape closes it, and reopening starts
// clean with a freshly minted pair link.
func TestInviteDialogBackdropAndEscapeDismissCleanly(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	link1, code1 := inviteFixturePairLink(t, false)
	h.fake.setRoute("POST", "/api/v1/pair", 200, pairGrantJSONBody(t, link1, code1, "direct"))
	openInviteDialogMenu(t, tt, "Direct")
	awaitInviteReady(t, tt)

	panel := invitePanel(t, tt)
	// Click inside panel empty padding area (header title text).
	tt.ClickAt(panel.Bounds.X+panel.Bounds.W/2, panel.Bounds.Y+30)
	tt.Frame()
	if !h.d.inviteOpen {
		t.Fatal("click inside panel dismissed dialog")
	}

	// Click outside the panel on the backdrop.
	winW := float32(tt.Image().Bounds().Dx())
	outX := panel.Bounds.X - 20
	if outX < 2 {
		outX = panel.Bounds.X + panel.Bounds.W + 20
	}
	if outX < 2 || outX > winW-2 {
		t.Fatalf("cannot find outside click point for panel %+v window width %.1f", panel.Bounds, winW)
	}
	tt.ClickAt(outX, 10)
	tt.Frame()
	if h.d.inviteOpen {
		t.Fatal("clicking backdrop outside dialog did not close it")
	}

	// Reopen with a second freshly minted link and close via Escape.
	link2, code2 := inviteFixturePairLink(t, true)
	h.fake.setRoute("POST", "/api/v1/pair", 200, pairGrantJSONBody(t, link2, code2, "direct"))
	openInviteDialogMenu(t, tt, "Direct")
	awaitSettings(t, tt, func() bool {
		in, ok := tt.AccessByRole(ui.RoleTextField, "Pairing link")
		return ok && in.Value == link2
	}, "reopened dialog shows second minted link")
	if link1 == link2 {
		t.Fatal("relay fixture link should differ from direct fixture link")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if h.d.inviteOpen {
		t.Fatal("Escape did not close invite dialog")
	}
	h.d.mu.Lock()
	cleared := h.d.inviteCopyLinkAt.IsZero() && h.d.inviteCopyErr == "" && h.d.inviteQR == nil
	h.d.mu.Unlock()
	if !cleared {
		t.Error("closing invite dialog did not clear copy/QR transient state")
	}
}

// Relay flavor links are longer; the dialog still renders a scannable QR and
// two contained read-only inputs without horizontal overflow, and the mint
// request asks for the relay flavor.
func TestInviteDialogRelayLinkFlavorRendersCompactly(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	link, code := inviteFixturePairLink(t, true)
	h.fake.setRoute("POST", "/api/v1/pair", 200, pairGrantJSONBody(t, link, code, "relay"))
	server, _, ok := h.d.activeServer()
	if !ok {
		t.Fatal("no active server for relay invite")
	}
	h.d.mintPairing(server, "relay")
	awaitInviteReady(t, tt)

	if body := h.fake.lastPost("/pair"); !strings.Contains(body, `"link":"relay"`) {
		t.Errorf("relay mint body = %s, want link relay", body)
	}
	panel := invitePanel(t, tt)
	if len(actionButtonsInside(tt, panel)) != 2 {
		t.Errorf("relay invite must still have exactly 2 copy icon buttons")
	}
	urlIn, _ := tt.AccessByRole(ui.RoleTextField, "Pairing link")
	if urlIn.Value != link || urlIn.Bounds.X+urlIn.Bounds.W > panel.Bounds.X+panel.Bounds.W {
		t.Errorf("long relay link input overflows panel or wrong value: %+v vs panel %+v", urlIn.Bounds, panel.Bounds)
	}
	if _, ok := tt.AccessByRole(ui.RoleImage, "Pairing QR code"); !ok {
		t.Error("relay invite QR image missing")
	}
}

// While minting the dialog shows a fixed-footprint skeleton with no copy
// buttons; a mint failure shows inline error plus retry, and retrying mints a
// fresh code back into the ready view without closing the dialog.
func TestInviteDialogBusySkeletonAndErrorRetry(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	link, code := inviteFixturePairLink(t, false)
	release := h.fake.holdRoute("POST", "/api/v1/pair")
	openInviteDialogMenu(t, tt, "Direct")
	awaitSettings(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.inviteOpen && h.d.pairBusy
	}, "invite busy state before mint answer")
	tt.Advance(400 * time.Millisecond)
	tt.Frame()

	if _, ok := tt.AccessByRole(ui.RoleButton, "Copy link"); ok {
		t.Error("busy skeleton must not show copy buttons")
	}
	if _, ok := tt.AccessByRole(ui.RoleTextField, "Pairing link"); ok {
		t.Error("busy skeleton must not show value inputs yet")
	}
	busyPanel := invitePanel(t, tt)

	release(500, `{"error":{"type":"server_error","code":"mint_failed","message":"pairing storage unavailable"}}`)
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "pairing storage unavailable") }, "mint error message")
	tt.Advance(400 * time.Millisecond)
	tt.Frame()
	errPanel := invitePanel(t, tt)
	if math.Abs(float64(errPanel.Bounds.W-busyPanel.Bounds.W)) > 1 {
		t.Errorf("width changed between busy and error: %.1f vs %.1f", busyPanel.Bounds.W, errPanel.Bounds.W)
	}
	retry, ok := tt.AccessByRole(ui.RoleButton, "Generate a new code")
	if !ok {
		t.Fatalf("error retry button missing: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Close"); ok {
		t.Error("error state must not add a Close button")
	}

	h.fake.setRoute("POST", "/api/v1/pair", 200, pairGrantJSONBody(t, link, code, "direct"))
	tt.ClickAt(retry.Bounds.X+retry.Bounds.W/2, retry.Bounds.Y+retry.Bounds.H/2)
	awaitInviteReady(t, tt)
	readyPanel := invitePanel(t, tt)
	if math.Abs(float64(readyPanel.Bounds.H-busyPanel.Bounds.H)) > 8 {
		t.Errorf("busy skeleton height %.1f should match ready dialog height %.1f", busyPanel.Bounds.H, readyPanel.Bounds.H)
	}
	urlIn, _ := tt.AccessByRole(ui.RoleTextField, "Pairing link")
	if urlIn.Value != link || !h.d.inviteOpen {
		t.Errorf("retry did not recover into ready dialog: value len=%d open=%v", len(urlIn.Value), h.d.inviteOpen)
	}
}
