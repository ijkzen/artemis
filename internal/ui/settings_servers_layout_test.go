package ui

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// The Servers page's geometry is measured, not eyeballed: the tile lists
// scroll horizontally inside the reading column, each tile a fixed 216-DIP
// bordered card with its 8-DIP gaps, the two cards stack with the shared
// card gap, and both headers' icon triggers sit 28 by 28 at the column's
// trailing edge. The behavior tests prove the menus' renames and removals
// reach the registry, the secret store, and the device route.

const (
	serversLayoutWidth = 840
	serversTestFingerA = "sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
	serversTestFingerB = "sha256:02030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f2021"
	serversTestDevice  = "dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
)

// serversLayoutHarness opens the Servers page with two saved servers in
// the registry and one paired device on the active server.
func serversLayoutHarness(t *testing.T) (*desktopHarness, *ui.Tester) {
	t.Helper()
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/devices", 200, `{"items":[
		{"id":"`+serversTestDevice+`","name":"Phone","nameCustom":true,"createdAt":5,
		 "metadata":{"os":"darwin","osVersion":"15.2","hostname":"phone.local","appVersion":"1.0","clientKind":"desktop"}}]}`)
	for _, entry := range []clientcore.ServerEntry{
		{ID: serversTestFingerA, Name: "Build box", Endpoint: "https://build.example.test",
			Pin: serversTestFingerA, DeviceID: serversTestDevice, Link: clientcore.LinkDirect},
		{ID: serversTestFingerB, Name: "Relay box", Endpoint: "https://relay.example.test",
			Pin: serversTestFingerB, Link: clientcore.LinkDirect},
	} {
		if err := h.d.registry.Put(entry); err != nil {
			t.Fatalf("registry.Put: %v", err)
		}
	}
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Servers"); err != nil {
		t.Fatalf("open the Servers page: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Phone") && textsContain(tt.Texts(), "Relay box")
	}, "the servers page's tiles")
	tt.Frame()
	return h, tt
}

// TestSettingsServersLayoutFollowsMeasuredSpec proves the page's numbers:
// the fixed tile width, the tile gap, the headers' 28-DIP triggers aligned
// at the trailing edge, and card two below card one.

// TestSettingsServersLayoutHoldsAtTwoTimesText proves the page reads at
// 200% text: every tile and trigger stays inside the window.

// TestSettingsServersShowsTheManagedChild proves card one lists the app's
// own server even though it never enters the registry: a selectable fixed
// tile without a menu, dropped again once its identity is among the saved
// entries.
func TestSettingsServersShowsTheManagedChild(t *testing.T) {
	h := newDesktopHarness(t)
	managedFinger := "sha256:030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f202122"
	h.d.managed = &ManagedServer{}
	h.d.managed.mu.Lock()
	h.d.managed.fingerprint = managedFinger
	h.d.managed.endpoint = "https://127.0.0.1:5201"
	h.d.managed.mu.Unlock()
	h.fake.setRoute("GET", "/api/v1/devices", 200, `{"items":[]}`)

	// Attach the child the way attachManaged does: the discovered pin, the
	// state directory's local token, the managed link.
	cfg := wireConnection(h.fake)
	cfg.Tokens = clientcore.StaticTokenSource("managed-token")
	cfg.Link = clientcore.LinkManaged
	server, err := h.d.Core().Attach(managedFinger, cfg)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitLive(t, server)

	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Servers"); err != nil {
		t.Fatalf("open the Servers page: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Local server")
	}, "the managed child's tile")
	if textsContain(tt.Texts(), "No servers yet") {
		t.Errorf("the empty hint shows beside the managed child's tile")
	}
	if err := tt.Click("Manage Local server"); err == nil {
		t.Errorf("the managed child's tile offers a menu")
	}

	// The tile activates the child, the way a saved server's tile does.
	if err := tt.Click("Local server"); err != nil {
		t.Fatalf("the managed child's tile is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.activeServerID == managedFinger
	}, "the managed child's activation")

	// A shorter synthesized tile sits level with its taller neighbours:
	// the row stretches its tiles to one height instead of the default
	// centering, which floats a two-line tile mid-line beside a three-line
	// one.
	second := "sha256:0405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20212223"
	if err := h.d.registry.Put(clientcore.ServerEntry{
		ID: second, Name: "Second box", Endpoint: "https://second.example.test",
		Pin: second, Link: clientcore.LinkDirect,
	}); err != nil {
		t.Fatalf("registry.Put: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Second box")
	}, "the saved neighbour tile")
	tt.Frame()
	short := layoutRect(t, tt, ui.RoleButton, "Local server")
	tall := layoutRect(t, tt, ui.RoleButton, "Second box")
	if short.Y != tall.Y || short.H != tall.H {
		t.Errorf("the tiles do not share the row's height: local %.1f..%.1f vs second %.1f..%.1f",
			short.Y, short.Y+short.H, tall.Y, tall.Y+tall.H)
	}

	// An entry saved under the same identity replaces the synthesized tile.
	if err := h.d.registry.Put(clientcore.ServerEntry{
		ID: managedFinger, Name: "Saved local", Endpoint: "https://local.example.test",
		Pin: managedFinger, Link: clientcore.LinkDirect,
	}); err != nil {
		t.Fatalf("registry.Put: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Saved local") && !textsContain(tt.Texts(), "Local server")
	}, "the saved entry in the synthesized tile's place")
}

// TestShellSettingsServersRenamesAndRemoves proves the tile menus: a
// server rename lands on the registry and the shell's display name, a
// device rename reaches the device route, and a server's removal revokes
// the client's device on the server before the entry, the token, and the
// relay ticket go.
func TestShellSettingsServersRenamesAndRemoves(t *testing.T) {
	h, tt := serversLayoutHarness(t)

	// Attach the first registry entry the way the shell's own path does,
	// with the device identity the removal's revoke needs.
	entry, ok := h.d.registry.Get(serversTestFingerA)
	if !ok {
		t.Fatalf("the seeded entry is gone")
	}
	identity := clientcore.DeviceIdentity{
		ID:   serversTestDevice,
		Info: func() clientkit.DeviceInfo { return clientkit.LocalDeviceInfo(clientkit.KindDesktop) },
	}
	server, err := h.d.Core().AttachDevice(entry.ID, wireConnection(h.fake), identity)
	if err != nil {
		t.Fatalf("AttachDevice: %v", err)
	}
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitLive(t, server)
	h.d.setServerName(entry.ID, entry.Name)
	h.fake.setRoute("PATCH", "/api/v1/devices/"+serversTestDevice, 200,
		`{"id":"`+serversTestDevice+`","name":"Renamed Phone","createdAt":5}`)
	h.fake.setRoute("DELETE", "/api/v1/devices/"+serversTestDevice, 204, "")
	h.d.selectServer(entry.ID)

	tt.Frame()
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Phone")
	}, "the device tile on the renamed server")

	// The device tile carries the facts it reported, element by element.
	if !textsContain(tt.Texts(), "macOS 15.2 · phone.local") {
		t.Errorf("the device tile lost the reported platform: %q", tt.Texts())
	}
	if !textsContain(tt.Texts(), "Desktop · artemis 1.0") {
		t.Errorf("the device tile lost the reported client: %q", tt.Texts())
	}

	// The server tile's menu renames the entry.
	if err := tt.Click("Manage Build box"); err != nil {
		t.Fatalf("the server tile's menu is not clickable: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Rename"); err != nil {
		t.Fatalf("the server menu's rename is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Rename server")
	}, "the rename dialog")
	clickField(t, tt, "Name")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("Renamed box")
	tt.Frame()
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("the rename's save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Renamed box")
	}, "the renamed tile")
	renamed, ok := h.d.registry.Get(serversTestFingerA)
	if !ok || renamed.Name != "Renamed box" {
		t.Fatalf("registry entry = %+v, want the new name", renamed)
	}

	// The device tile's menu renames the device on the server.
	if err := tt.Click("Manage Phone"); err != nil {
		t.Fatalf("the tile menu is not clickable: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Rename"); err != nil {
		t.Fatalf("the device menu's rename is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Rename device")
	}, "the device rename dialog")
	clickField(t, tt, "Name")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("Renamed Phone")
	tt.Frame()
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("the device rename's save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return h.fake.postHits("/"+serversTestDevice) > 0
	}, "the device rename route")

	// The server tile's menu removes the entry: the revoke goes first,
	// while the token still works, then the local state goes.
	h.d.mu.Lock()
	active := h.d.activeServerID
	h.d.mu.Unlock()
	if active != serversTestFingerA {
		t.Fatalf("the active server is %q, want the seeded one", active)
	}
	if err := tt.Click("Manage Renamed box"); err != nil {
		t.Fatalf("the server tile's menu is not clickable: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("the server menu's delete is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Removes the local entry")
	}, "the removal confirmation")
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("the confirmation's delete is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return h.fake.deleteHits("/"+serversTestDevice) > 0
	}, "the device revoke")
	awaitSettings(t, tt, func() bool {
		return len(readRegistryMaybe(t, h.d.cfg.RegistryPath)) == 1
	}, "the registry without the removed entry")
	if _, ok := h.secrets.Get(serversTestFingerA); ok {
		t.Errorf("the removed server's token is still in the secret store")
	}
}

// TestShellSettingsServersRelayDialogWritesTheStanza proves the unconfigured
// path of the relay dialog: it opens straight in edit state with Apply
// disabled until required fields fill, and a successful apply leaves the
// dialog open in read-only state with the saved values and no echoed token.
func TestShellSettingsServersRelayDialogWritesTheStanza(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", 200,
		`{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":"global","sources":[],"diagnostics":[],"values":{},"updated":1}`)
	h.fake.setRoute("PATCH", "/api/v1/relay", 200,
		`{"configured":true,"url":"wss://relay.example.com","relayId":"rly_ABCDEFGHIJKLMNOPQRSTUV","pairLink":"auto",
		  "capabilities":["attachments","jobs","pty","compaction","commands","session-fork","session-export","session-import","pairing","automations","config","providers","models","relay"]}`)

	// The clients card's more menu carries the relay setting.
	if err := tt.Click("More actions"); err != nil {
		t.Fatalf("the more trigger is not clickable: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Relay settings"); err != nil {
		t.Fatalf("the relay item is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Relay URL") && textsContain(tt.Texts(), "Apply")
	}, "the relay dialog in edit state")
	// Until all required fields are filled Apply stays disabled (an empty
	// unconfigured stanza still requires its token).
	applyInfo, ok := tt.AccessByRole(ui.RoleButton, "Apply")
	if !ok || !applyInfo.Disabled {
		t.Fatalf("Apply should start disabled when unconfigured: ok=%v %+v", ok, applyInfo)
	}
	for _, field := range []struct{ label, value string }{
		{"Relay URL", "wss://relay.example.com"},
		{"Relay ID", "rly_ABCDEFGHIJKLMNOPQRSTUV"},
		{"Relay token", "relay-token-value"},
	} {
		clickField(t, tt, field.label)
		tt.Type(field.value)
	}
	tt.Frame()
	applyInfo, _ = tt.AccessByRole(ui.RoleButton, "Apply")
	if applyInfo.Disabled {
		t.Fatal("Apply stayed disabled after filling all three fields")
	}
	if err := tt.Click("Apply"); err != nil {
		t.Fatalf("the relay's apply is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return h.fake.postHits("/relay") > 0
	}, "the relay patch")
	if body := h.fake.lastPost("/relay"); !strings.Contains(body, `"url":"wss://relay.example.com"`) ||
		!strings.Contains(body, `"relayId":"rly_ABCDEFGHIJKLMNOPQRSTUV"`) ||
		!strings.Contains(body, `"token":"relay-token-value"`) {
		t.Errorf("the relay patch body = %s", body)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "The relay applies at once") && textsContain(tt.Texts(), "Edit")
	}, "the read-only relay form after apply")
	// Dialog stayed open in read-only state (no input boxes) and token draft wiped.
	if !h.d.relayOpen || h.d.relayEditing || h.d.relayForm.token != "" {
		t.Errorf("after apply: open=%v editing=%v token=%q, want open read-only with empty token draft",
			h.d.relayOpen, h.d.relayEditing, h.d.relayForm.token)
	}
	if _, ok := tt.AccessByRole(ui.RoleTextField, "Relay token"); ok {
		t.Error("read-only summary must not render a token input box")
	}
	for _, s := range tt.Texts() {
		if strings.Contains(s, "relay-token-value") {
			t.Errorf("plaintext token leaked on screen: %q", s)
		}
	}
	if !hasExactText(tt, relayTokenMask) {
		t.Error("read-only summary should draw the token mask text")
	}
}

// TestRenameDialogHandlesConcurrentWorkerCompletion protects the rename
// dialog's open/error state lock domain: submitRename's worker writes
// renameOpen and renameErr under d.mu while UI frames build concurrently.
// Pumping frames across success-close, error-stay-open, and reopen must stay
// race-free under -race and preserve close and error behavior.
func TestRenameDialogHandlesConcurrentWorkerCompletion(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	h.fake.setRoute("PATCH", "/api/v1/devices/"+serversTestDevice, 500,
		`{"error":{"code":"rename_failed","message":"rename rejected"}}`)

	pumpUntil := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if cond() {
				return
			}
			runtime.Gosched()
		}
		t.Fatalf("timed out pumping frames until %s", what)
	}
	renameOpen := func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.renameOpen
	}
	renameErr := func() string {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.renameErr
	}
	openDeviceRename := func(value string) {
		t.Helper()
		if err := tt.Click("Manage Phone"); err != nil {
			t.Fatalf("device menu trigger: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Rename"); err != nil {
			t.Fatalf("device rename item: %v", err)
		}
		awaitSettings(t, tt, func() bool {
			return textsContain(tt.Texts(), "Rename device")
		}, "device rename dialog")
		clickField(t, tt, "Name")
		tt.Key(ui.Cmd, ui.KeyA)
		tt.Type(value)
		tt.Frame()
	}

	// Round 1: server rename (local registry worker) completes and closes
	// the dialog while frames keep rebuilding it.
	if err := tt.Click("Manage Build box"); err != nil {
		t.Fatalf("server menu trigger: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Rename"); err != nil {
		t.Fatalf("server rename item: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Rename server") }, "server rename dialog")
	clickField(t, tt, "Name")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("Race Free Box")
	tt.Frame()
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("server rename save: %v", err)
	}
	pumpUntil("server rename to close", func() bool { return !renameOpen() })

	// Round 2: device rename worker fails; the dialog stays open and renders
	// renameErr while frames rebuild concurrently.
	openDeviceRename("Phone 2")
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("device rename save: %v", err)
	}
	pumpUntil("device rename error to record", func() bool { return renameErr() != "" })
	if !renameOpen() {
		t.Fatal("failed rename closed the dialog")
	}
	// Cancel closes the open dialog cleanly under the same lock.
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("rename cancel: %v", err)
	}
	pumpUntil("cancelled rename dialog to close", func() bool { return !renameOpen() })

	// Round 3: reopening clears the previous error, and Escape dismisses via
	// Modal's dismissed return path.
	openDeviceRename("Phone 3")
	if got := renameErr(); got != "" {
		t.Errorf("reopened rename dialog kept stale error %q", got)
	}
	tt.Key(0, ui.KeyEscape)
	pumpUntil("escape to dismiss rename dialog", func() bool { return !renameOpen() })
}
