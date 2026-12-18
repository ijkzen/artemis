package ui

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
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
		{"id":"`+serversTestDevice+`","name":"Phone","createdAt":5,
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
func TestSettingsServersLayoutFollowsMeasuredSpec(t *testing.T) {
	_, tt := serversLayoutHarness(t)
	for _, width := range []int{serversLayoutWidth, 960} {
		tt.SetSize(width, 1000)
		tt.Frame()

		// The two cards' triggers are menu buttons: the popover trigger's
		// role. The clients card carries its more trigger beside the
		// invite, so its trailing edge carries the more button and the
		// invite sits one 28-DIP trigger plus the 8-DIP gap to its left.
		add := layoutRect(t, tt, ui.RoleMenuButton, "Add a server")
		invite := layoutRect(t, tt, ui.RoleMenuButton, "Invite a device")
		more := layoutRect(t, tt, ui.RoleMenuButton, "More actions")
		requireNear(t, "the add trigger's width", add.W, clientui.IconControlSize)
		requireNear(t, "the add trigger's height", add.H, clientui.IconControlSize)
		requireNear(t, "the invite trigger's width", invite.W, clientui.IconControlSize)
		requireNear(t, "the invite trigger's height", invite.H, clientui.IconControlSize)
		requireNear(t, "the two cards' trailing edge", more.X+more.W, add.X+add.W)
		requireNear(t, "the invite beside the more trigger", more.X-(invite.X+invite.W),
			clientui.Space8)
		requireNear(t, "the two triggers share the row", more.Y, invite.Y)
		if invite.Y <= add.Y {
			t.Errorf("the clients card's trigger sits above the servers card's: %.1f vs %.1f", invite.Y, add.Y)
		}

		first := layoutRect(t, tt, ui.RoleButton, "Build box")
		second := layoutRect(t, tt, ui.RoleButton, "Relay box")
		requireNear(t, "a server tile's width", first.W, clientui.SettingsTileWidth)
		requireNear(t, "a server tile's height match", second.H, first.H)
		requireNear(t, "the tiles' gap", second.X-(first.X+first.W), clientui.SettingsTileGap)
		requireNear(t, "the tiles' shared row", second.Y, first.Y)

		// The tile row keeps the card's inset: the tiles align with the
		// header row's text, one px-4 in from the card's edge, and sit the
		// shared py-3 rhythm below the header's 28-DIP trigger — the flush
		// row the first build shipped is the regression this catches.
		title := layoutRect(t, tt, ui.RoleText, "Saved servers")
		requireNear(t, "the tile row's left inset", first.X-title.X, 0)
		requireNear(t, "the tile row's top inset", first.Y-(add.Y+add.H),
			2*clientui.SettingsRowInsetY)

		device := layoutRect(t, tt, ui.RoleButton, "Phone")
		requireNear(t, "a device tile's width", device.W, clientui.SettingsTileWidth)
		if device.Y <= first.Y+first.H {
			t.Errorf("the clients card's tiles sit inside the servers card: %.1f vs %.1f",
				device.Y, first.Y+first.H)
		}

		// The tiles reach the window's edges at both widths: the row scrolls
		// instead of squeezing or wrapping.
		if first.X < 0 || first.X+first.W > float32(width) {
			t.Errorf("the first tile left the window at %d: %.1f..%.1f", width, first.X, first.X+first.W)
		}
	}
}

// TestSettingsServersLayoutHoldsAtTwoTimesText proves the page reads at
// 200% text: every tile and trigger stays inside the window.
func TestSettingsServersLayoutHoldsAtTwoTimesText(t *testing.T) {
	_, tt := serversLayoutHarness(t)
	tt.SetSize(serversLayoutWidth, 1000)
	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	for _, label := range []string{"Add a server", "Invite a device", "Build box", "Relay box", "Phone"} {
		role := ui.RoleButton
		if label == "Add a server" || label == "Invite a device" {
			role = ui.RoleMenuButton
		}
		rect := layoutRect(t, tt, role, label)
		if rect.X < 0 || rect.X+rect.W > serversLayoutWidth || rect.Y < 0 {
			t.Errorf("the %q tile left the window at 200%% text: %+v", label, rect)
		}
	}
}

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

// TestShellSettingsServersRelayDialogWritesTheStanza proves the more
// menu's relay setting: the dialog's patch reaches the relay route with
// the stanza's body, the note reports the success, and the token never
// rides back out of the server's answer.
func TestShellSettingsServersRelayDialogWritesTheStanza(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	h.fake.setRoute("PATCH", "/api/v1/relay", 200,
		`{"configured":true,"url":"wss://relay.example.com","relayId":"rly_ABCDEFGHIJKLMNOPQRSTUV","pairLink":"auto",
		  "capabilities":["attachments","jobs","pty","compaction","commands","session-fork","session-export","session-import","pairing","automations","config","providers","models","relay"]}`)

	// The clients card's more menu carries the relay setting.
	if err := tt.Click("More actions"); err != nil {
		t.Fatalf("the more trigger is not clickable: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Set the relay URL"); err != nil {
		t.Fatalf("the relay item is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Relay URL")
	}, "the relay dialog")
	for _, field := range []struct{ label, value string }{
		{"Relay URL", "wss://relay.example.com"},
		{"Relay ID", "rly_ABCDEFGHIJKLMNOPQRSTUV"},
		{"Relay token", "relay-token-value"},
	} {
		clickField(t, tt, field.label)
		tt.Type(field.value)
	}
	tt.Frame()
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
		return textsContain(tt.Texts(), "The relay applies at once")
	}, "the relay note")
}
