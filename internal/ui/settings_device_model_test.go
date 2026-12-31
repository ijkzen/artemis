package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestDesktopDeviceTilePrefersModelAndHonorsLiveManualRename proves card two's
// rendered tiles replace a legacy stored "Android" label with the reported
// model, and a live rename to nameCustom=true takes over and survives a later
// model refresh. Desktop's system line keeps its hostname suffix.
func TestDesktopDeviceTilePrefersModelAndHonorsLiveManualRename(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	path := "/api/v1/devices"

	h.fake.setRoute("GET", path, 200, `{"items":[
		{"id":"`+serversTestDevice+`","name":"Android","nameCustom":false,"createdAt":5,
		 "metadata":{"os":"android","osVersion":"17","model":"Xiaomi 17","hostname":"localhost","appVersion":"0.1.13","clientKind":"mobile"}},
		{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abd","name":"Mac","nameCustom":false,"createdAt":6,
		 "metadata":{"os":"darwin","osVersion":"15.2","hostname":"studio.lan","model":"MacBook Pro (14-inch, M4, 2024)","appVersion":"0.1.13","clientKind":"desktop"}}]}`)
	h.fake.publish(wireEnvelope("devices.changed", "", `{}`))
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "MacBook Pro (14-inch, M4, 2024)")
	}, "model-first device titles")

	if _, ok := tt.AccessByRole(ui.RoleButton, "Xiaomi 17"); !ok {
		t.Errorf("legacy Android row did not render model title: %v", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Android"); ok {
		t.Errorf("stale stored Android label still rendered as tile title: %v", tt.Texts())
	}
	if !textsContain(tt.Texts(), "Android 17") {
		t.Errorf("device system version missing: %v", tt.Texts())
	}
	if !textsContain(tt.Texts(), "macOS 15.2 · studio.lan") {
		t.Errorf("desktop system line lost its hostname suffix: %v", tt.Texts())
	}

	// Another client (or this one) renames the row on the server and the phone
	// later reports a newer model; nameCustom must keep the manual title on top.
	h.fake.setRoute("GET", path, 200, `{"items":[
		{"id":"`+serversTestDevice+`","name":"主力手机","nameCustom":true,"createdAt":5,
		 "metadata":{"os":"android","osVersion":"17","model":"Xiaomi 17 Ultra","hostname":"localhost","appVersion":"0.1.13","clientKind":"mobile"}},
		{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abd","name":"Mac","nameCustom":false,"createdAt":6,
		 "metadata":{"os":"darwin","osVersion":"15.2","hostname":"studio.lan","model":"MacBook Pro (14-inch, M4, 2024)","appVersion":"0.1.13","clientKind":"desktop"}}]}`)
	h.fake.publish(wireEnvelope("devices.changed", "", `{}`))
	awaitSettings(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleButton, "主力手机")
		return ok
	}, "manual rename to replace the model title")

	if _, ok := tt.AccessByRole(ui.RoleButton, "Xiaomi 17 Ultra"); ok {
		t.Errorf("model overrode a manual custom name: %v", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Xiaomi 17"); ok {
		t.Errorf("old model title stayed on the button alongside custom name: %v", tt.Texts())
	}
}
