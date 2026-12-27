package mobileui

import (
	"net/http"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestMobileDevicesSettingsLiveRefetchesOnDevicesChanged proves the mobile
// Servers card also follows server device changes without popping and
// re-pushing the route or going through settings search: a newly paired
// device appearing on the server shows up on the open card by itself.
func TestMobileDevicesSettingsLiveRefetchesOnDevicesChanged(t *testing.T) {
	h := newMobileHarness(t)
	path := "/api/v1/devices"
	h.fake.setRoute("GET", path, http.StatusOK, `{"items":[
		{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc","name":"This Phone","createdAt":5,
		 "metadata":{"os":"android","appVersion":"0.1.2","clientKind":"mobile"}}]}`)
	attachTestServer(t, h)
	openSettingsList(t, h)
	h.m.openSettingsCategory("servers")
	tt := h.tt
	tt.Advance(350 * time.Millisecond)
	tt.Frame()
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("This Phone")
	}, "initial paired device row")

	before := h.fake.getHits(path)
	h.fake.setRoute("GET", path, http.StatusOK, `{"items":[
		{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc","name":"This Phone","createdAt":5,
		 "metadata":{"os":"android","appVersion":"0.1.2","clientKind":"mobile"}},
		{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abd","name":"Relay Phone Two","createdAt":8,
		 "metadata":{"os":"android","appVersion":"0.1.2","clientKind":"mobile"}}]}`)
	h.fake.publish(wireTransientEnvelope("devices.changed", "",
		`{"deviceID":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abd"}`))

	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return h.fake.getHits(path) > before && tt.HasText("Relay Phone Two")
	}, "mobile devices card to show the newly paired device without re-opening")

	// Settles instead of polling every frame.
	for i := 0; i < 20; i++ {
		tt.Frame()
		time.Sleep(3 * time.Millisecond)
	}
	settled := h.fake.getHits(path)
	for i := 0; i < 15; i++ {
		tt.Frame()
		time.Sleep(3 * time.Millisecond)
	}
	if got := h.fake.getHits(path); got != settled {
		t.Errorf("mobile devices card kept refetching after settling: %d -> %d", settled, got)
	}
}
