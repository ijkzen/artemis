package mobileui

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestMobileDeviceCardShowsModelAndAndroidReleaseWithoutSuffix proves the
// mobile Clients card renders the marketing model instead of a stored Android
// label, renders "Android 17" as the whole second meta line (no hostname
// suffix), and lets a live manual rename override the model.
func TestMobileDeviceCardShowsModelAndAndroidReleaseWithoutSuffix(t *testing.T) {
	h := newMobileHarness(t)
	path := "/api/v1/devices"
	deviceID := "dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	h.fake.setRoute(http.MethodGet, path, http.StatusOK, `{"items":[
		{"id":"`+deviceID+`","name":"Android","nameCustom":false,"createdAt":5,
		 "metadata":{"os":"android","osVersion":"17","model":"Xiaomi 17","hostname":"localhost","appVersion":"0.1.13","clientKind":"mobile"}}]}`)
	attachTestServer(t, h)
	openSettingsList(t, h)
	h.m.openSettingsCategory("servers")
	tt := h.tt
	tt.Advance(350 * time.Millisecond)
	tt.Frame()
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return exactMobileText(tt, "Xiaomi 17")
	}, "mobile device model title")

	if exactMobileText(tt, "Android") {
		t.Errorf("stale Android auto label rendered as exact text: %v", tt.Texts())
	}
	if !exactMobileText(tt, "Android 17") {
		t.Errorf("Android 17 line missing: %v", tt.Texts())
	}
	for _, text := range tt.Texts() {
		if strings.Contains(text, "Android 17 ·") || text == "localhost" {
			t.Errorf("mobile second line leaked a hostname suffix (%q): %v", text, tt.Texts())
		}
	}

	h.fake.setRoute(http.MethodGet, path, http.StatusOK, `{"items":[
		{"id":"`+deviceID+`","name":"主力手机","nameCustom":true,"createdAt":5,
		 "metadata":{"os":"android","osVersion":"17.1","model":"Xiaomi 17 Ultra","hostname":"localhost","appVersion":"0.1.13","clientKind":"mobile"}}]}`)
	h.fake.publish(wireTransientEnvelope("devices.changed", "", `{"deviceID":"`+deviceID+`"}`))
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return exactMobileText(tt, "主力手机")
	}, "mobile manual custom title after devices.changed")

	if exactMobileText(tt, "Xiaomi 17 Ultra") {
		t.Errorf("mobile model overrode manual name: %v", tt.Texts())
	}
	if !exactMobileText(tt, "Android 17.1") {
		t.Errorf("mobile system version did not refresh to Android 17.1: %v", tt.Texts())
	}
}

func exactMobileText(tt *ui.Tester, want string) bool {
	for _, text := range tt.Texts() {
		if text == want {
			return true
		}
	}
	return false
}
