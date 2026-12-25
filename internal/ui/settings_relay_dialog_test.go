package ui

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// clearAndType focuses an editable text field by accessible label, moves to
// the end, clears existing text, and types the new value.
func clearAndType(t *testing.T, tt *ui.Tester, label, value string) {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleTextField, label)
	if !ok {
		t.Fatalf("editable text field %q missing: %q", label, tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
	tt.Key(0, ui.KeyEnd)
	for i := 0; i < 64; i++ {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Frame()
	if value != "" {
		tt.Type(value)
	}
	tt.Frame()
}

func inputField(t *testing.T, tt *ui.Tester, label string) ui.AccessInfo {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleTextField, label)
	if !ok {
		t.Fatalf("text field %q missing: %q", label, tt.Texts())
	}
	return info
}

func openRelaySettings(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if err := tt.Click("More actions"); err != nil {
		t.Fatalf("more trigger: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Relay settings"); err != nil {
		t.Fatalf("relay menu item: %v", err)
	}
	tt.Frame()
}

// assertRelayDialogLayout pins the measured dialog contract on its real
// rendered frame: one 420-wide compact panel, header close X near the top,
// exactly two action buttons in the dialog sharing one row at the bottom
// inset inside the panel, and no third row or stray buttons.
func assertRelayDialogLayout(t *testing.T, tt *ui.Tester, maxHeight float32) {
	t.Helper()
	// Settle the modal entrance transition before measuring bounds.
	tt.Advance(400 * time.Millisecond)
	tt.Frame()
	var panel ui.AccessInfo
	foundPanel := false
	var buttons []ui.AccessInfo
	closeX := ui.AccessInfo{}
	foundClose := false
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleDialog && info.Name == "Relay settings" {
			panel, foundPanel = info, true
			continue
		}
		if info.Role == ui.RoleButton && info.Name == "Close" {
			closeX, foundClose = info, true
		}
	}
	if !foundPanel {
		t.Fatalf("relay dialog panel missing")
	}
	for _, info := range tt.AccessAll() {
		if info.Role != ui.RoleButton || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
			continue
		}
		// Skip the header close X; collect action buttons inside the panel.
		if info.Name == "Close" && info.Bounds.H <= 28 {
			continue
		}
		cx := info.Bounds.X + info.Bounds.W/2
		cy := info.Bounds.Y + info.Bounds.H/2
		if cx > panel.Bounds.X && cx < panel.Bounds.X+panel.Bounds.W &&
			cy > panel.Bounds.Y && cy < panel.Bounds.Y+panel.Bounds.H {
			buttons = append(buttons, info)
		}
	}
	if len(buttons) != 2 {
		t.Fatalf("dialog must have exactly 2 action buttons, got %d: %+v", len(buttons), buttons)
	}
	if math.Abs(float64(buttons[0].Bounds.Y-buttons[1].Bounds.Y)) > 1 {
		t.Fatalf("action buttons are not on one row: y0=%.1f y1=%.1f", buttons[0].Bounds.Y, buttons[1].Bounds.Y)
	}
	for _, b := range buttons {
		if b.Bounds.X < panel.Bounds.X || b.Bounds.X+b.Bounds.W > panel.Bounds.X+panel.Bounds.W+1 {
			t.Errorf("button %q overflows panel horizontally: %+v vs panel %+v", b.Name, b.Bounds, panel.Bounds)
		}
		bottomInset := (panel.Bounds.Y + panel.Bounds.H) - (b.Bounds.Y + b.Bounds.H)
		if bottomInset < 16 || bottomInset > 26 {
			t.Errorf("button %q bottom inset = %.1f, want panel 20 DIP padding (16..26)", b.Name, bottomInset)
		}
	}
	if !foundClose || closeX.Bounds.W != 24 || closeX.Bounds.H != 24 {
		t.Errorf("header ghost close X missing or not 24x24: %+v", closeX)
	}
	if panel.Bounds.W < 416 || panel.Bounds.W > 424 {
		t.Errorf("dialog width = %.1f, want 420", panel.Bounds.W)
	}
	if panel.Bounds.H > maxHeight {
		t.Errorf("dialog height = %.1f, want compact <= %.1f", panel.Bounds.H, maxHeight)
	}
}

const relayConfigValuesBody = `{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":"global","sources":[],"diagnostics":[],"values":{"relay":{"url":"wss://relay.one.test","relayId":"rly_ABCDEFGHIJKLMNOPQRSTUV","name":"home-mac","pairLink":"relay","token":"[REDACTED]"}},"updated":1}`

// A server with a configured relay opens the dialog in the read-only summary
// view: borderless label/value rows (no text-input boxes), masked token,
// pairing mode, left Clear and right Edit on one row, and a header close X.
func TestRelayDialogConfiguredOpensReadOnlyAndBlocksTyping(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", 200, relayConfigValuesBody)
	openRelaySettings(t, tt)

	awaitSettings(t, tt, func() bool {
		return hasExactText(tt, "Relay") && hasExactText(tt, "wss://relay.one.test")
	}, "read-only relay summary values")

	for _, want := range []string{"wss://relay.one.test", "rly_ABCDEFGHIJKLMNOPQRSTUV", relayTokenMask, "Relay settings"} {
		if !hasExactText(tt, want) {
			t.Errorf("read-only value %q not rendered: %q", want, tt.Texts())
		}
	}
	if _, ok := tt.AccessByRole(ui.RoleTextField, "Relay URL"); ok {
		t.Error("read-only summary must not render input boxes")
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Apply"); ok {
		t.Error("Apply must not render in read-only state")
	}
	assertRelayDialogLayout(t, tt, 290)

	// Typing anywhere with no focused editable input cannot alter saved values.
	tt.Type("GARBAGE")
	tt.Frame()
	if !hasExactText(tt, "wss://relay.one.test") || h.d.relayForm.token != "" {
		t.Error("read-only summary mutated on stray typing")
	}

	// Header close X closes the dialog.
	if err := tt.Click("Close"); err != nil {
		t.Fatalf("click header Close X: %v", err)
	}
	tt.Frame()
	if h.d.relayOpen {
		t.Error("header Close X did not close dialog")
	}
}

// Clicking Edit switches from summary rows to three prefilled inputs; Cancel
// restores summary without writing. Submitting with blank token omits token,
// keeps pairLink, and returns to the read-only summary with the new URL.
func TestRelayDialogEditCancelAndBlankTokenSubmit(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", 200, relayConfigValuesBody)
	h.fake.setRoute("PATCH", "/api/v1/relay", 200,
		`{"configured":true,"url":"wss://relay.two.test","relayId":"rly_ABCDEFGHIJKLMNOPQRSTUV","pairLink":"relay",
		  "capabilities":["pairing","relay"]}`)

	openRelaySettings(t, tt)
	awaitSettings(t, tt, func() bool { return hasExactText(tt, "wss://relay.one.test") }, "read-only loaded")

	if err := tt.Click("Edit"); err != nil {
		t.Fatalf("click Edit: %v", err)
	}
	tt.Frame()
	if url := inputField(t, tt, "Relay URL"); url.ReadOnly || url.Value != "wss://relay.one.test" {
		t.Fatalf("URL in edit state = %+v", url)
	}
	if tok := inputField(t, tt, "Relay token"); tok.ReadOnly || !tok.Password || tok.Value != "" {
		t.Errorf("token field in edit state should be empty, editable, and masked: %+v", tok)
	}
	assertRelayDialogLayout(t, tt, 460)

	clearAndType(t, tt, "Relay URL", "wss://draft-should-be-cancelled.test")
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("click Cancel in edit: %v", err)
	}
	tt.Frame()
	if !hasExactText(tt, "wss://relay.one.test") || hasExactText(tt, "wss://draft-should-be-cancelled.test") {
		t.Errorf("cancel did not restore saved summary URL: %q", tt.Texts())
	}
	if h.fake.postHits("/relay") != 0 {
		t.Fatal("cancel sent a relay PATCH")
	}

	if err := tt.Click("Edit"); err != nil {
		t.Fatalf("click Edit second time: %v", err)
	}
	tt.Frame()
	clearAndType(t, tt, "Relay URL", "wss://relay.two.test")
	apply, ok := tt.AccessByRole(ui.RoleButton, "Apply")
	if !ok || apply.Disabled {
		t.Fatalf("Apply should be armed with blank token on a configured relay: %+v", apply)
	}
	if err := tt.Click("Apply"); err != nil {
		t.Fatalf("click Apply: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return h.fake.postHits("/relay") == 1 && textsContain(tt.Texts(), "The relay applies at once")
	}, "apply completion and return to read-only")

	body := h.fake.lastPost("/relay")
	if strings.Contains(body, `"token"`) {
		t.Errorf("blank token must not be sent (server keeps stored token), body = %s", body)
	}
	if !strings.Contains(body, `"url":"wss://relay.two.test"`) || !strings.Contains(body, `"pairLink":"relay"`) {
		t.Errorf("PATCH lost edited URL or stored pairLink: %s", body)
	}
	if !h.d.relayOpen || h.d.relayEditing {
		t.Errorf("dialog must stay open in read-only after submit: open=%v editing=%v", h.d.relayOpen, h.d.relayEditing)
	}
	if !hasExactText(tt, "wss://relay.two.test") {
		t.Errorf("new URL not shown in read-only summary: %q", tt.Texts())
	}
	tt.Frame()
	assertRelayDialogLayout(t, tt, 320)
}

// Replacing the token writes it once and never keeps plaintext in the draft
// or rendered text once back in read-only.
func TestRelayDialogNewTokenNeverLingersInReadOnly(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", 200, relayConfigValuesBody)
	h.fake.setRoute("PATCH", "/api/v1/relay", 200,
		`{"configured":true,"url":"wss://relay.one.test","relayId":"rly_ABCDEFGHIJKLMNOPQRSTUV","pairLink":"auto",
		  "capabilities":["pairing","relay"]}`)

	openRelaySettings(t, tt)
	awaitSettings(t, tt, func() bool { return hasExactText(tt, "wss://relay.one.test") }, "read-only loaded")
	if err := tt.Click("Edit"); err != nil {
		t.Fatalf("click Edit: %v", err)
	}
	tt.Frame()
	const secretToken = "brand-new-secret-relay-token-987654321"
	clearAndType(t, tt, "Relay token", secretToken)
	if err := tt.Click("Apply"); err != nil {
		t.Fatalf("click Apply: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return h.fake.postHits("/relay") == 1 && textsContain(tt.Texts(), "The relay applies at once")
	}, "token update applied")
	if !strings.Contains(h.fake.lastPost("/relay"), `"token":"`+secretToken+`"`) {
		t.Errorf("PATCH did not carry the new token: %s", h.fake.lastPost("/relay"))
	}
	if h.d.relayForm.token != "" {
		t.Errorf("token draft not wiped after save: %q", h.d.relayForm.token)
	}
	for _, s := range tt.Texts() {
		if strings.Contains(s, secretToken) {
			t.Errorf("plaintext token rendered on screen: %q", s)
		}
	}
}

// Clear switches to its own compact confirmation view with two buttons;
// confirming sends an empty PATCH and lands on an editable unconfigured form.
func TestRelayDialogClearRequiresConfirmAndSendsEmptyObject(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", 200, relayConfigValuesBody)
	h.fake.setRoute("PATCH", "/api/v1/relay", 200, `{"configured":false,"capabilities":["pairing"]}`)

	openRelaySettings(t, tt)
	awaitSettings(t, tt, func() bool { return hasExactText(tt, "wss://relay.one.test") }, "read-only with clear")

	if err := tt.Click("Clear relay"); err != nil {
		t.Fatalf("click Clear relay: %v", err)
	}
	tt.Frame()
	if !textsContain(tt.Texts(), "Clearing stops relay forwarding") {
		t.Fatal("clear confirmation copy missing")
	}
	assertRelayDialogLayout(t, tt, 300)
	if h.fake.postHits("/relay") != 0 {
		t.Fatal("clicking Clear relay alone must not send PATCH before confirmation")
	}
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("cancel clear confirmation: %v", err)
	}
	tt.Frame()
	if h.fake.postHits("/relay") != 0 || !hasExactText(tt, "wss://relay.one.test") {
		t.Fatal("cancelling clear confirmation did not return to read-only cleanly")
	}

	if err := tt.Click("Clear relay"); err != nil {
		t.Fatalf("reopen clear confirmation: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Confirm clear"); err != nil {
		t.Fatalf("confirm clear: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return h.fake.postHits("/relay") == 1 && textsContain(tt.Texts(), "The relay is cleared")
	}, "relay cleared and dialog in unconfigured edit state")

	if got := strings.TrimSpace(h.fake.lastPost("/relay")); got != "{}" {
		t.Errorf("clear PATCH body = %q, want {}", got)
	}
	if !h.d.relayOpen || !h.d.relayEditing || h.d.relaySaved.Configured {
		t.Errorf("after clear: open=%v editing=%v configured=%v, want open edit unconfigured",
			h.d.relayOpen, h.d.relayEditing, h.d.relaySaved.Configured)
	}
	tt.Frame()
	if got := inputField(t, tt, "Relay URL"); got.Value != "" {
		t.Errorf("URL after clear should be empty and editable: %+v", got)
	}
	assertRelayDialogLayout(t, tt, 460)
}
