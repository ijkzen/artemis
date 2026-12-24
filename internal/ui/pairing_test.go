package ui

import (
	"crypto/tls"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/tlsutil"
)

// The artemis://pair deep link: validated before any network call, then a
// confirmation screen that probes the server's identity and fingerprint
// before anything is claimed or stored.

// textsHas reports whether the tester's texts carry the needle.
func textsHas(tt *ui.Tester, needle string) bool {
	for _, text := range tt.Texts() {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

// pairTestServer is a TLS test server whose identity a deep link payload
// carries, wired to a wire fake that answers /meta and the claim.
type pairTestServer struct {
	identity *tlsutil.Identity
	server   *httptest.Server
	fake     *wireServer
}

func newPairTestServer(t *testing.T) *pairTestServer {
	t.Helper()
	identity, err := tlsutil.LoadOrCreate(t.TempDir(), []string{"127.0.0.1", "localhost"})
	if err != nil {
		t.Fatalf("tlsutil.LoadOrCreate: %v", err)
	}
	fake := newWireServer()
	generated := httptest.NewUnstartedServer(fake)
	generated.TLS = &tls.Config{Certificates: []tls.Certificate{identity.Certificate}}
	generated.StartTLS()
	t.Cleanup(generated.Close)
	return &pairTestServer{identity: identity, server: generated, fake: fake}
}

// pairLink builds a canonical artemis://pair link for the server.
func (p *pairTestServer) pairLink(endpoint string) string {
	code := strings.Repeat("A", 43)
	link, err := clientkit.FormatPairLink(clientkit.PairingPayload{
		Version:       clientkit.PairLinkVersion,
		Endpoint:      endpoint,
		Code:          code,
		Fingerprint:   p.identity.Fingerprint(),
		ProtocolMajor: 1,
		ServerName:    "pair-test",
	})
	if err != nil {
		panic(err)
	}
	return link
}

// pairDeadline is the wait the pairing tests give their background work.
func pairDeadline() time.Time {
	return time.Now().Add(30 * time.Second)
}

// A deep link is validated before any network call: a malformed link lands
// nowhere and calls nothing.
func TestDeepLinkRefusesGarbageBeforeAnyNetwork(t *testing.T) {
	h := newDesktopHarness(t)
	before := h.fake.getHits("/meta")

	for _, link := range []string{
		"artemis://pair",
		"artemis://other?version=1",
		"https://example.com/pair",
		"artemis://pair?version=9&endpoint=https%3A%2F%2Fa.test%3A443&code=" + strings.Repeat("A", 43) +
			"&fingerprint=sha256%3A0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20&protocol=1",
	} {
		h.d.handleDeepLink(link)
	}
	if pending := h.d.pairConfirmLocked(); pending.payload != nil {
		t.Fatalf("a malformed link opened the confirmation screen")
	}
	if calls := h.fake.getHits("/meta"); calls != before {
		t.Errorf("the malformed links reached the network: %d → %d", before, calls)
	}
}

// A valid link lands on a confirmation screen that carries the payload's
// endpoint and fingerprint, still without a network call.
func TestDeepLinkOpensTheConfirmationScreen(t *testing.T) {
	pair := newPairTestServer(t)
	h := newDesktopHarness(t)
	before := h.fake.getHits("/meta")

	h.d.handleDeepLink(pair.pairLink(pair.server.URL))
	tt := ui.NewTester(func(c *ui.Context) { h.d.pairConfirmDialog(c) }, 1280, 820)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()

	if pending := h.d.pairConfirmLocked(); pending.payload == nil {
		t.Fatalf("the confirmation dialog never opened")
	}
	if info, ok := tt.AccessByRole(ui.RoleDialog, "Pair a server"); !ok || info.Bounds.W <= 0 {
		t.Fatalf("the pairing dialog is not a labelled dialog in the tree: %+v / %v", info, ok)
	} else if fp, ok := tt.Find(pair.identity.Fingerprint()); !ok ||
		fp.X < info.Bounds.X || fp.X+fp.W > info.Bounds.X+info.Bounds.W {
		t.Errorf("the fingerprint escapes the dialog panel: rect=%+v ok=%v dialog=%+v", fp, ok, info.Bounds)
	}
	if !textsHas(tt, pair.server.URL) {
		t.Errorf("the dialog is missing the endpoint: %q", tt.Texts())
	}
	if !textsHas(tt, pair.identity.Fingerprint()) {
		t.Errorf("the dialog is missing the fingerprint: %q", tt.Texts())
	}
	if calls := h.fake.getHits("/meta"); calls != before {
		t.Errorf("opening the confirmation reached the network: %d → %d", before, calls)
	}
}

// Confirm probes the endpoint over its pinned fingerprint first, then —
// only once the identity answers — claims the code and stores the server.
func TestDeepLinkConfirmProbesBeforeClaiming(t *testing.T) {
	pair := newPairTestServer(t)
	h := newDesktopHarness(t)
	// The server's identity matches its certificate, so the stored server
	// attaches after the claim.
	pair.fake.setMeta(`{"protocolVersion":"1.0.0","minClientVersion":"0.1.0","eventSchemaVersion":1,
		"capabilities":["worktrees"],"serverVersion":"pair-test","fingerprint":"` + pair.identity.Fingerprint() + `"}`)
	pair.fake.setPairClaim(`{"device":{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc","name":"desktop","createdAt":1},
		"token":"dev_token_pair","server":{"endpoint":"` + pair.server.URL + `","protocolVersion":"1.0.0",
		"serverVersion":"1","fingerprint":"` + pair.identity.Fingerprint() + `"},
		"link":{"kind":"direct","endpoint":"` + pair.server.URL + `"}}`)

	// The probe starts as part of landing, and the claim waits for the
	// user's confirm on the verified identity.
	h.d.handleDeepLink(pair.pairLink(pair.server.URL))
	tt := ui.NewTester(func(c *ui.Context) { h.d.pairConfirmDialog(c) }, 1280, 820)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	deadline := pairDeadline()
	for {
		state := h.d.pairConfirmLocked()
		if state.probed == probeVerified {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the probe never verified: probed %v err %q", state.probed, state.probeErr)
		}
		tt.Frame()
	}
	tt.Advance(time.Second)
	tt.Frame()
	if claims := pair.fake.pairClaimCount(); claims != 0 {
		t.Fatalf("the claim ran before the user confirmed: %d", claims)
	}
	if !textsHas(tt, "protocol 1") {
		t.Errorf("the probed identity is missing: %q", tt.Texts())
	}
	if err := tt.Click("Pair"); err != nil {
		t.Fatalf("the confirm button is not clickable after the probe: %v", err)
	}
	deadline = pairDeadline()
	for h.d.pairConfirmLocked().claimed == "" {
		if time.Now().After(deadline) {
			t.Fatalf("the claim never landed: %+v", h.d.pairConfirmLocked())
		}
		tt.Frame()
	}
	if claims := pair.fake.pairClaimCount(); claims != 1 {
		t.Errorf("claims = %d, want one", claims)
	}
	// The registry carries the paired server, and the token the secret
	// store alone.
	h.d.mu.Lock()
	entries := len(h.d.registry.Servers())
	h.d.mu.Unlock()
	if entries != 1 {
		t.Errorf("registry entries = %d, want the paired server", entries)
	}
	if token, ok := h.secrets.Get(pair.identity.Fingerprint()); !ok || token != "dev_token_pair" {
		t.Errorf("secret store = %q/%v, want the paired token", token, ok)
	}
}

// A mismatched certificate stops at the probe: the confirmation says so and
// nothing is claimed.
func TestDeepLinkRefusesAMismatchedCertificate(t *testing.T) {
	pair := newPairTestServer(t)
	other := newPairTestServer(t)
	h := newDesktopHarness(t)

	// The link pins pair's fingerprint, but names other's endpoint: the
	// probe refuses the certificate and the claim never runs.
	h.d.handleDeepLink(pair.pairLink(other.server.URL))
	tt := ui.NewTester(func(c *ui.Context) { h.d.pairConfirmDialog(c) }, 1280, 820)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	deadline := pairDeadline()
	for {
		state := h.d.pairConfirmLocked()
		if state.probed == probeMismatch {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the probe never failed: probed %v err %q", state.probed, state.probeErr)
		}
		tt.Frame()
	}
	tt.Advance(time.Second)
	tt.Frame()
	if !textsHas(tt, "does not match") {
		t.Errorf("the mismatch notice is missing: %q", tt.Texts())
	}
	if claims := pair.fake.pairClaimCount() + other.fake.pairClaimCount(); claims != 0 {
		t.Errorf("the mismatch claimed anyway: %d", claims)
	}
}

// The pairing confirmation is the desktop's shared modal inside the main
// window view: it mounts over both the shell and Settings, and Cancel and
// Escape both drop the pending confirmation.
func TestPairConfirmDialogMountsOverShellAndSettingsAndDismisses(t *testing.T) {
	pair := newPairTestServer(t)
	h := newDesktopHarness(t)
	h.d.handleDeepLink(pair.pairLink(pair.server.URL))

	h.tt.Frame()
	h.tt.Advance(time.Second)
	h.tt.Frame()
	if _, ok := h.tt.AccessByRole(ui.RoleDialog, "Pair a server"); !ok {
		t.Fatalf("the pairing modal is missing over the shell")
	}
	if err := h.tt.Click("Cancel"); err != nil {
		t.Fatalf("click Cancel: %v", err)
	}
	h.tt.Frame()
	if h.d.pairConfirmLocked().payload != nil {
		t.Fatalf("Cancel left a pending confirmation")
	}
	if _, ok := h.tt.AccessByRole(ui.RoleDialog, "Pair a server"); ok {
		t.Fatalf("the modal stayed open after Cancel")
	}

	h.d.mu.Lock()
	h.d.settingsOpen = true
	h.d.mu.Unlock()
	h.d.handleDeepLink(pair.pairLink(pair.server.URL))
	h.tt.Frame()
	h.tt.Advance(time.Second)
	h.tt.Frame()
	if _, ok := h.tt.AccessByRole(ui.RoleDialog, "Pair a server"); !ok {
		t.Fatalf("the pairing modal did not mount over Settings")
	}
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if h.d.pairConfirmLocked().payload != nil {
		t.Fatalf("Escape left a pending confirmation")
	}
}
