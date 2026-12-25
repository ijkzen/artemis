package mobileui

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func tapRelaySheetButton(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleButton, label)
	if !ok || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
		t.Fatalf("relay sheet button %q not visible: %q", label, tt.Texts())
	}
	if info.Bounds.H < 44 {
		t.Fatalf("relay sheet button %q height = %.1f, want >= 44 touch target", label, info.Bounds.H)
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
}

func hasExactMobileText(tt *ui.Tester, want string) bool {
	for _, s := range tt.Texts() {
		if s == want {
			return true
		}
	}
	return false
}

func clickMobileRelayInput(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleTextField, label)
	if !ok {
		t.Fatalf("mobile relay input %q missing: %q", label, tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
}

// The mobile relay sheet mirrors desktop's contract: configured opens a
// borderless read-only summary (no text input boxes, masked token), Edit
// opens editable fields, submitting with a blank token omits it and returns
// to the summary, and Clear asks confirmation before sending {}.
func TestMobileRelaySheetReadOnlyEditAndClearCycle(t *testing.T) {
	h := newMobileHarness(t)
	attachTestServer(t, h)
	server, _, ok := h.m.activeServer()
	if !ok {
		t.Fatal("no active server after attachTestServer")
	}

	configuredBody := `{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":"global","sources":[],"diagnostics":[],"values":{"relay":{"url":"wss://relay.mobile.test","relayId":"rly_ABCDEFGHIJKLMNOPQRSTUV","name":"phone-mac","pairLink":"auto","token":"[REDACTED]"}},"updated":1}`
	h.fake.setRoute("GET", "/api/v1/config", 200, configuredBody)
	// The real UpdateRelay echoes the persisted stanza's URL and relay ID back.
	h.fake.setRoute("PATCH", "/api/v1/relay", 200,
		`{"configured":true,"url":"wss://relay.mobile.test","relayId":"rly_ZYXWVUTSRQPONMLKJIHGF","pairLink":"auto","capabilities":["pairing","relay"]}`)

	m := h.m
	tt := openAuditSettings(t, h)
	m.openRelaySheet(server)
	tt.Frame()
	awaitMobile(t, tt, func(_ *ui.Tester) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return !m.relayLoading
	}, "relay sheet initial load")
	settleMobileSheet(tt)

	// Read-only summary: values as text, no input boxes, masked token.
	if _, ok := tt.AccessByRole(ui.RoleTextField, "Relay URL"); ok {
		t.Fatal("mobile read-only summary must not render input boxes")
	}
	for _, want := range []string{"wss://relay.mobile.test", "rly_ABCDEFGHIJKLMNOPQRSTUV", relayTokenMask} {
		if !hasExactMobileText(tt, want) {
			t.Fatalf("mobile read-only summary missing %q: %q", want, tt.Texts())
		}
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Edit"); !ok {
		t.Fatal("Edit button missing in mobile read-only state")
	}

	// Edit switches fields to editable; submit with blank token keeps token server-side.
	tapRelaySheetButton(t, tt, "Edit")
	if url := mobileInputValue(t, tt, "Relay URL"); url != "wss://relay.mobile.test" {
		t.Fatalf("edit URL should start prefilled with saved URL, got %q", url)
	}
	clickMobileRelayInput(t, tt, "Relay ID")
	tt.Key(0, ui.KeyEnd)
	for i := 0; i < 40; i++ {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Frame()
	tt.Type("rly_ZYXWVUTSRQPONMLKJIHGF")
	tt.Frame()
	tapRelaySheetButton(t, tt, "Apply")
	awaitMobile(t, tt, func(_ *ui.Tester) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return !m.relayBusy && !m.relayEditing && m.relayNote != ""
	}, "mobile apply returns to read-only")
	settleMobileSheet(tt)

	body := h.fake.lastPost("/relay")
	if strings.Contains(body, `"token"`) {
		t.Errorf("mobile blank-token apply must omit token: %s", body)
	}
	if !strings.Contains(body, `"relayId":"rly_ZYXWVUTSRQPONMLKJIHGF"`) {
		t.Errorf("mobile apply PATCH body lost new Relay ID: %s", body)
	}
	if _, ok := tt.AccessByRole(ui.RoleTextField, "Relay ID"); ok {
		t.Error("mobile sheet must be back in read-only without input boxes")
	}
	if !hasExactMobileText(tt, "rly_ZYXWVUTSRQPONMLKJIHGF") {
		t.Error("updated Relay ID missing from read-only summary after apply")
	}

	// Clear requires inline confirmation and sends {}.
	tapRelaySheetButton(t, tt, "Clear relay")
	if _, ok := tt.AccessByRole(ui.RoleButton, "Confirm clear"); !ok {
		t.Fatal("Confirm clear button missing after tapping Clear relay")
	}
	if h.fake.postHits("/relay") != 1 {
		t.Fatalf("clear confirm prompt must not send PATCH: hits=%d", h.fake.postHits("/relay"))
	}
	h.fake.setRoute("PATCH", "/api/v1/relay", 200, `{"configured":false,"capabilities":["pairing"]}`)
	tapRelaySheetButton(t, tt, "Confirm clear")
	awaitMobile(t, tt, func(_ *ui.Tester) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return !m.relayBusy && m.relayEditing && !m.relaySaved.Configured
	}, "mobile clear completes into unconfigured edit state")
	if got := strings.TrimSpace(h.fake.lastPost("/relay")); got != "{}" {
		t.Errorf("mobile clear PATCH body = %q, want {}", got)
	}
	if !m.relayOpen {
		t.Error("mobile sheet closed instead of showing cleared edit state")
	}
}

func mobileInputValue(t *testing.T, tt *ui.Tester, label string) string {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleTextField, label)
	if !ok {
		t.Fatalf("mobile input %q missing: %q", label, tt.Texts())
	}
	return info.Value
}
