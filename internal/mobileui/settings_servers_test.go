package mobileui

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// The touch settings' servers page mirrors the desktop's: the tile menus
// rename devices through the device route, and a server's removal revokes
// the client's device before the local entry goes.
func TestMobileSettingsServersRenameAndRevoke(t *testing.T) {
	h := newMobileHarness(t)
	const device = "dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	const finger = "sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
	h.fake.setRoute("GET", "/api/v1/devices", 200, `{"items":[
		{"id":"`+device+`","name":"Phone","createdAt":5,
		 "metadata":{"os":"darwin","osVersion":"15.2","hostname":"phone.local","appVersion":"1.0","clientKind":"desktop"}}]}`)
	h.fake.setRoute("PATCH", "/api/v1/devices/"+device, 200,
		`{"id":"`+device+`","name":"Renamed Phone","createdAt":5}`)
	h.fake.setRoute("DELETE", "/api/v1/devices/"+device, 204, "")

	entry := clientcore.ServerEntry{
		ID: finger, Name: "Build box", Endpoint: "https://build.example.test",
		Pin: finger, DeviceID: device, Link: clientcore.LinkDirect,
	}
	if err := h.m.registry.Put(entry); err != nil {
		t.Fatalf("registry.Put: %v", err)
	}
	if err := h.m.secrets().Put(finger, "device-token"); err != nil {
		t.Fatalf("secrets.Put: %v", err)
	}
	connection := clientkit.ConnectionConfig{
		Endpoint:      "http://artemis.invalid",
		Pin:           [32]byte{0x02},
		Tokens:        clientkit.StaticToken("test-token"),
		Transport:     clientkit.NewHandlerTransport(h.fake),
		ClientVersion: "0.1.0",
	}
	server, err := h.m.core.AttachDevice(finger, connection, deviceIdentityFor(entry, clientkit.KindMobile))
	if err != nil {
		t.Fatalf("AttachDevice: %v", err)
	}
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitLive(t, server)
	h.m.setServerName(finger, entry.Name)

	tt := h.tt
	tt.Frame()
	// The Settings tab lives on the bottom bar, a root destination: a
	// pushed page hides it, so the switch starts from the workspace list.
	h.openWorkspacesPage()
	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("switch to settings: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Servers")
	}, "the settings list")
	if err := tt.Click("Servers"); err != nil {
		t.Fatalf("open the servers category: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Saved servers") && tt.HasText("Phone")
	}, "the servers page's tiles")

	// The device's tile carries the facts it reported.
	if !tt.HasText("macOS 15.2 · phone.local") {
		t.Errorf("the device tile lost the reported platform: %q", tt.Texts())
	}

	// A held finger on the device's tile opens its action sheet, and the
	// sheet renames the device through its route.
	longPressElement(t, tt, "Phone")
	if err := tt.Click("Rename"); err != nil {
		t.Fatalf("the sheet's rename action is not clickable: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Rename device")
	}, "the rename sheet")
	overlaySettle(tt)
	// The sheet opens pre-filled with the device's name; an emptied draft
	// holds the save disabled, so the rename route waits for real text.
	h.m.mu.Lock()
	h.m.renameValue = ""
	h.m.mu.Unlock()
	tt.Frame()
	save, ok := tt.AccessByRole(ui.RoleButton, "Save")
	if !ok || !save.Disabled {
		t.Fatalf("the blank draft's save is not disabled: %+v (found %v)", save, ok)
	}
	// The device route also carries this client's own facts report, so the
	// no-write assertion counts hits from here, not from the start.
	baseline := h.fake.postHits("/" + device)
	tt.ClickAt(save.Bounds.X+save.Bounds.W/2, save.Bounds.Y+save.Bounds.H/2)
	tt.Frame()
	if h.fake.postHits("/"+device) != baseline {
		t.Fatalf("the blank draft's save fired the rename: %d → %d hits", baseline, h.fake.postHits("/"+device))
	}
	// The touch sheet's field takes no headless keyboard, so the test
	// writes the binding the field edits and drives the save through the
	// sheet's button; a focused field would hold the pointer.
	h.m.mu.Lock()
	h.m.renameValue = "Renamed Phone"
	h.m.mu.Unlock()
	tt.Frame()
	if dir := os.Getenv("ARTEMIS_UI_SNAPSHOT"); dir != "" {
		writeMobileSnapshot(t, dir, "mobile-rename-sheet.png", tt)
	}
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("the rename's save is not clickable: %v", err)
	}
	// The route's hit must be the rename, not another device's live
	// report: the body carries the new name.
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return strings.Contains(h.fake.lastPost("/"+device), `"name":"Renamed Phone"`)
	}, "the device rename route")
	_ = dumpMobileStacks()
	_ = dumpMobileStacks()
	// The rename sheet closes on its save's outcome: the worker flips the
	// flag, the next frame drops the sheet, and the next tap waits for
	// both, or the sheet's backdrop takes the click.
	// The sheet exits on a spring: pump the tester's clock by the second
	// per round, so the convergence rides the tester's clock rather than
	// the wall clock's frame cadence under load.
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		h.m.mu.Lock()
		closed := !h.m.renameOpen
		h.m.mu.Unlock()
		tt.Advance(250 * time.Millisecond)
		tt.Frame()
		return closed && !tt.HasText("Rename device")
	}, "the rename sheet to close")

	// The server tile's action sheet removes the entry: the revoke goes
	// first, while the token still works.
	longPressElement(t, tt, "Build box")
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("the sheet's delete action is not clickable: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Removes the local entry")
	}, "the removal confirmation")
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("the confirmation's delete is not clickable: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return h.fake.deleteHits("/api/v1/devices/"+device) > 0
	}, "the device revoke")
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return len(readRegistryMaybeMobile(t, h.m.cfg.RegistryPath)) == 0
	}, "the emptied registry")
}

// dumpMobileStacks writes every goroutine's stack for the stall probe.
func dumpMobileStacks() string {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	_ = os.WriteFile("/tmp/mobile-stall.dump", buf, 0o600)
	return ""
}

// readRegistryMaybeMobile reads the touch shell's registry file, tolerating
// its absence.
func readRegistryMaybeMobile(t *testing.T, path string) []clientcore.ServerEntry {
	t.Helper()
	registry, err := clientcore.OpenRegistry(path)
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	return registry.Servers()
}

// TestMobileSettingsRevokedDeviceDeletes proves a revoked device's tile
// carries the delete that removes its row for good: the confirm names the
// record, the DELETE reaches the device route a second time, and the
// refetch drops the tile from the list.
func TestMobileSettingsRevokedDeviceDeletes(t *testing.T) {
	h := newMobileHarness(t)
	const active = "dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	const revoked = "dev_0192f3a0-7b1c-7d2e-8f3a-000000000009"
	h.fake.setRoute("GET", "/api/v1/devices", 200, `{"items":[
		{"id":"`+active+`","name":"Phone","createdAt":5,
		 "metadata":{"os":"darwin","osVersion":"15.2","hostname":"phone.local","appVersion":"1.0","clientKind":"desktop"}},
		{"id":"`+revoked+`","name":"Old phone","createdAt":1,"revokedAt":9,
		 "metadata":{"os":"android","osVersion":"16","hostname":"localhost","appVersion":"1.0","clientKind":"mobile"}}]}`)
	h.fake.setRoute("DELETE", "/api/v1/devices/"+revoked, 204, "")
	attachTestServer(t, h)

	tt := h.tt
	// A wider window fits both tiles, so the flow's clicks land; the tile
	// row's own horizontal scroll is the phone's narrow-window behavior.
	tt.SetSize(460, 844)
	tt.Frame()
	h.openWorkspacesPage()
	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("switch to settings: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool { return tt.HasText("Servers") }, "the settings list")
	if err := tt.Click("Servers"); err != nil {
		t.Fatalf("open the servers category: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Phone") && tt.HasText("Old phone")
	}, "the devices' tiles")

	// A held finger on the revoked tile opens its action sheet, whose
	// delete names the record, not a revocation.
	longPressElement(t, tt, "Old phone")
	if err := tt.Click("Delete the revoked device"); err != nil {
		t.Fatalf("the sheet's delete action is not clickable: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Deletes Old phone's record from the list for good")
	}, "the delete confirmation")
	overlaySettle(tt)
	// The delete's refetch answers with the list the deleted row left: the
	// route flips before the confirm, whose chain — delete, refetch — runs
	// entirely inside the process before the test's next line.
	h.fake.setRoute("GET", "/api/v1/devices", 200, `{"items":[
		{"id":"`+active+`","name":"Phone","createdAt":5,
		 "metadata":{"os":"darwin","osVersion":"15.2","hostname":"phone.local","appVersion":"1.0","clientKind":"desktop"}}]}`)
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("the delete's confirm is not clickable: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.deleteHits("/api/v1/devices/"+revoked) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the delete never reached the server")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The refetch drops the tile: only the active device remains.
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Phone") && !tt.HasText("Old phone")
	}, "the devices' list without the deleted row")
}
