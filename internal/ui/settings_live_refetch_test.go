package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// settleFrames renders n frames over real short delays and returns the GET
// hit count for path at the end.
func settleDeviceHits(tt *ui.Tester, h *desktopHarness, path string, frames int) int {
	for i := 0; i < frames; i++ {
		tt.Frame()
		time.Sleep(3 * time.Millisecond)
	}
	return h.fake.getHits(path)
}

// TestDevicesSettingsLiveRefetchesOnDevicesChanged proves the reported
// relay-pairing bug is gone: while the Servers settings page stays open (no
// tab switch, no refresh click), a server devices.changed event with the new
// device row on the server makes the new device appear by itself, and the
// page then settles without polling.
func TestDevicesSettingsLiveRefetchesOnDevicesChanged(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	path := "/api/v1/devices"

	// Simulate a phone claiming a relay pairing on the server.
	h.fake.setRoute("GET", path, 200, `{"items":[
		{"id":"`+serversTestDevice+`","name":"Phone","createdAt":5,
		 "metadata":{"os":"android","appVersion":"0.1.2","clientKind":"mobile"}},
		{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abd","name":"Relay Pixel","createdAt":9,
		 "metadata":{"os":"android","osVersion":"16","appVersion":"0.1.2","clientKind":"mobile"}}]}`)
	before := h.fake.getHits(path)
	h.fake.publish(wireEnvelope("devices.changed", "", `{"deviceID":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abd"}`))

	awaitSettings(t, tt, func() bool {
		return h.fake.getHits(path) > before && textsContain(tt.Texts(), "Relay Pixel")
	}, "the open Servers settings page to show the newly paired relay device")

	// And it settles: once fetched, frames alone issue no further requests.
	settled := settleDeviceHits(tt, h, path, 20)
	if got := h.fake.getHits(path); got != settled {
		t.Errorf("devices page kept refetching after settling: %d -> %d", settled, got)
	}
}

// TestDevicesSettingsErrorDoesNotHammerAndRecoversOnEvent proves a failed
// devices fetch settles on its error state (no per-frame request storm) and
// still recovers automatically on the next devices.changed event.
func TestDevicesSettingsErrorDoesNotHammerAndRecoversOnEvent(t *testing.T) {
	h, tt := serversLayoutHarness(t)
	path := "/api/v1/devices"

	before := h.fake.getHits(path)
	h.fake.setRoute("GET", path, 500, `{"error":{"message":"device store unavailable"}}`)
	h.fake.publish(wireEnvelope("devices.changed", "", `{}`))
	awaitSettings(t, tt, func() bool { return h.fake.getHits(path) > before }, "the failed devices fetch to complete")

	errHits := settleDeviceHits(tt, h, path, 25)
	if got := h.fake.getHits(path); got != errHits {
		t.Errorf("failed devices fetch kept retrying every frame: %d -> %d hits", errHits, got)
	}

	h.fake.setRoute("GET", path, 200, `{"items":[
		{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abe","name":"Recovered Device","createdAt":11,
		 "metadata":{"os":"android","clientKind":"mobile"}}]}`)
	h.fake.publish(wireEnvelope("devices.changed", "", `{}`))
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Recovered Device")
	}, "the devices page to recover on the next devices.changed event")
}

// TestAgentsCommandsSkillsListsRefetchLiveOnConfigUpdated proves the three
// definition lists share the same live config.updated invalidation they
// previously ignored (previously only the defaults card refreshed).
func TestAgentsCommandsSkillsListsRefetchLiveOnConfigUpdated(t *testing.T) {
	t.Run("agents", func(t *testing.T) {
		h := newDesktopHarness(t)
		tt := openAgentsSettings(t, h)
		path := agentsPath()
		newBody := strings.Replace(agentsWireList(), "The default agent.", "Live external agent edit. Executes tools.", 1)
		before := h.fake.getHits(path)
		h.fake.setRoute("GET", path, 200, newBody)
		h.fake.publish(wireEnvelope("config.updated", "", `{"revision":"cfg_live_agents_1","scope":"global"}`))
		awaitSettings(t, tt, func() bool {
			return h.fake.getHits(path) > before && textsContain(tt.Texts(), "Live external agent edit.")
		}, "agents list to refetch on config.updated")
	})

	t.Run("commands", func(t *testing.T) {
		h := newDesktopHarness(t)
		tt := openCommandsSettings(t, h)
		path := commandDefinitionsPath()
		newBody := strings.Replace(commandsWireList, "Review the working tree", "LIVE-COMMAND-EDITED", 1)
		before := h.fake.getHits(path)
		h.fake.setRoute("GET", path, 200, newBody)
		h.fake.publish(wireEnvelope("config.updated", "", `{"revision":"cfg_live_cmd_1","scope":"global"}`))
		awaitSettings(t, tt, func() bool {
			return h.fake.getHits(path) > before && textsContain(tt.Texts(), "LIVE-COMMAND-EDITED")
		}, "commands list to refetch on config.updated")
	})

	t.Run("skills", func(t *testing.T) {
		h := newDesktopHarness(t)
		tt := openSkillsSettings(t, h)
		path := skillsPath()
		newBody := strings.Replace(skillsWireList, "Write the release notes", "LIVE-SKILL-EDITED", 1)
		before := h.fake.getHits(path)
		h.fake.setRoute("GET", path, 200, newBody)
		h.fake.publish(wireEnvelope("config.updated", "", `{"revision":"cfg_live_skill_1","scope":"global"}`))
		awaitSettings(t, tt, func() bool {
			return h.fake.getHits(path) > before && textsContain(tt.Texts(), "LIVE-SKILL-EDITED")
		}, "skills list to refetch on config.updated")
	})
}

// TestProvidersListRefetchesOnCredentialsChanged proves an API key saved or
// deleted from another client (credentials.changed) refreshes the open
// Providers list even when no config.updated event or revision bump occurs.
func TestProvidersListRefetchesOnCredentialsChanged(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	revision := "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[
		{"id":"openai","name":"OpenAI","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":true,"auth":{"type":"store","configured":false,"source":"store"}}]}`)
	fake.setRoute("GET", "/api/v1/providers/openai", 200,
		`{"id":"openai","revision":"`+revision+`","source":"configured","provider":{"name":"OpenAI",
		 "protocol":"openai-chat","baseURL":"https://api.example.test/v1","auth":{"type":"store"},
		 "disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/openai/models", 200,
		`{"providerID":"openai","revision":"`+revision+`","models":[]}`)
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Providers & Models"); err != nil {
		t.Fatalf("open Providers & Models: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		_, ok := h.d.providerRowByID("openai")
		return ok
	}, "initial provider row")
	if row, _ := h.d.providerRowByID("openai"); row.credential {
		t.Fatal("provider started with stored credential badge set")
	}

	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[
		{"id":"openai","name":"OpenAI","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":true,"auth":{"type":"store","configured":true,"source":"store"}}]}`)
	before := fake.getHits("/api/v1/providers")
	h.fake.publish(wireEnvelope("credentials.changed", "", `{"scope":"providers","id":"openai"}`))
	awaitSettings(t, tt, func() bool {
		row, ok := h.d.providerRowByID("openai")
		return h.fake.getHits("/api/v1/providers") > before && ok && row.credential
	}, "provider list credential badge to update on credentials.changed")
}

// TestProviderDraftNeverOverwrittenByExternalConfigChange protects the
// user's draft-protection requirement: while a provider text field is
// focused with unsaved input, an external config.updated bumps stamps and
// refreshes the list, but the open provider's in-progress form value stays.
func TestProviderDraftNeverOverwrittenByExternalConfigChange(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	revision := "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[
		{"id":"openai","name":"OpenAI","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":true,"auth":{"type":"store","configured":true,"source":"store"}}]}`)
	docJSON := func(name, rev string) string {
		return `{"id":"openai","revision":"` + rev + `","source":"configured","provider":{"name":"` + name +
			`","protocol":"openai-chat","baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`
	}
	fake.setRoute("GET", "/api/v1/providers/openai", 200, docJSON("OpenAI", revision))
	fake.setRoute("GET", "/api/v1/providers/openai/models", 200,
		`{"providerID":"openai","revision":"`+revision+`","models":[]}`)
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Providers & Models"); err != nil {
		t.Fatalf("open Providers & Models: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Base URL") }, "provider editor")

	clickField(t, tt, "Name")
	tt.Type(" Local Unsaved Draft")
	tt.Frame()

	// Another client renames the provider externally while our field is
	// focused and dirty.
	fake.setRoute("GET", "/api/v1/providers/openai", 200, docJSON("External Name", "cfg_cccccccccccccccccccccccccccccccc"))
	fake.publish(wireEnvelope("config.updated", "", `{"revision":"cfg_cccccccccccccccccccccccccccccccc","scope":"global"}`))
	for i := 0; i < 25; i++ {
		tt.Frame()
		time.Sleep(3 * time.Millisecond)
	}
	nameField, ok := tt.AccessByRole(ui.RoleTextField, "Name")
	if !ok || nameField.Value != "OpenAI Local Unsaved Draft" {
		t.Fatalf("focused unsaved draft was clobbered: ok=%v value=%q", ok, nameField.Value)
	}
}

// TestAutomationsListRefetchesLiveOnAutomationsChanged proves the shared
// AutomationsController reloads the task list when the server broadcasts
// automations.changed (e.g. a scheduled run completed or another client
// edited a task) while the Automations page stays open, then settles.
func TestAutomationsListRefetchesLiveOnAutomationsChanged(t *testing.T) {
	now := time.Now().UnixMilli()
	h, tt := automationHarness(t, automationJSON(wireAutomation, "Daily digest", "active", true, now+3600_000))
	path := "/api/v1/automations"
	awaitSettings(t, tt, func() bool { return tt.HasText("Daily digest") }, "initial task card")

	h.fake.setRoute("GET", path, 200, `{"items":[
		`+automationJSON(wireAutomation, "Daily digest", "active", true, now+3600_000)+`,
		`+automationJSON(wireAutomationPaused, "Evening summary", "paused", false, now+7200_000)+`]}`)
	before := h.fake.getHits(path)
	h.fake.publish(wireEnvelope("automations.changed", "", `{}`))
	awaitSettings(t, tt, func() bool {
		return h.fake.getHits(path) > before && tt.HasText("Evening summary")
	}, "open Automations page to show the new task on automations.changed")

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
		t.Errorf("Automations list kept refetching after settling: %d -> %d", settled, got)
	}
}
