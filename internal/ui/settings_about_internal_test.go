package ui

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// Not t.Parallel(): every desktopHarness test in this package shares
// package-level state (e.g. notifyLogPath).

func aboutConfigBody(revision, channel string) string {
	return `{"revision":"` + revision + `","scope":"global","sources":[],"diagnostics":[],"values":{"model":"openai/gpt-5","defaultAgent":"build","updateChannel":"` + channel + `","shell":{"defaultTimeoutMs":120000,"maxTimeoutMs":600000}},"updated":1}`
}

// hasExactText matches a whole rendered text node: ui.Tester.HasText does
// substring matching, which the page's own description ("Switch between
// stable and beta...") would satisfy on its own.
func hasExactText(tt *ui.Tester, want string) bool {
	for _, text := range tt.Texts() {
		if text == want {
			return true
		}
	}
	return false
}

// Invariant: opening About directly (without visiting Config) fetches the
// active server's resolved channel, displays it as read-only text (never a
// select trigger), refetches once, and never writes config from About.
func TestAboutChannelIsReadOnlyServerValueWithoutWrites(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", 200, aboutConfigBody("cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "beta"))
	tt := settingsTester(t, h)
	settleFrames(tt, 3) // let the composer's attach-time config GET settle

	baseWrites := h.fake.postHits("/config")
	if err := tt.Click("About & Updates"); err != nil {
		t.Fatalf("open About: %v", err)
	}
	awaitSettings(t, tt, func() bool { return hasExactText(tt, "beta") }, "server's beta channel shown on About")

	if _, ok := tt.AccessByRole(ui.RoleMenuButton, "beta"); ok {
		t.Errorf("About still renders an editable beta channel select: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleMenuButton, "stable"); ok {
		t.Errorf("About renders a stable channel select trigger: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Change channel"); !ok {
		t.Errorf("About is missing the Change channel button: %q", tt.Texts())
	}

	getsLoaded := h.fake.getHits("/api/v1/config")
	settleFrames(tt, 25)
	if got := h.fake.getHits("/api/v1/config"); got != getsLoaded {
		t.Errorf("About kept refetching config while idle: GETs %d -> %d", getsLoaded, got)
	}
	if got := h.fake.postHits("/config"); got != baseWrites {
		t.Errorf("About wrote config while merely displaying it: PATCH delta %d", got-baseWrites)
	}

	// A server-side change followed by leaving and returning to About is
	// reflected in the read-only value (not a cached initial value).
	h.fake.setRoute("GET", "/api/v1/config", 200, aboutConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "stable"))
	if err := tt.Click("General"); err != nil {
		t.Fatalf("open General: %v", err)
	}
	tt.Frame()
	if err := tt.Click("About & Updates"); err != nil {
		t.Fatalf("reopen About: %v", err)
	}
	awaitSettings(t, tt, func() bool { return hasExactText(tt, "stable") }, "updated stable channel shown on About")
	if hasExactText(tt, "beta") {
		t.Errorf("About still shows the previous channel value after refetch: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleMenuButton, "stable"); ok {
		t.Errorf("returning to About introduced a channel select trigger")
	}
	if got := h.fake.postHits("/config"); got != baseWrites {
		t.Errorf("About sent PATCHes across the whole flow: PATCH delta %d", got-baseWrites)
	}
}

// Invariant: while another server's config fetch is still in flight, About
// never shows (or writes back) the previous server's cached channel.
func TestAboutChannelDoesNotShowOrWritePreviousServersChannel(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", 200, aboutConfigBody("cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "stable"))

	fake2 := newWireServer()
	fake2.setSync(wireSession, wireSessionSync())
	fake2.setRoute("GET", "/api/v1/config", 200, aboutConfigBody("cfg_cccccccccccccccccccccccccccccccc", "beta"))
	server2, err := h.d.Core().Attach("wire2", wireConnection(fake2))
	if err != nil {
		t.Fatalf("Attach wire2: %v", err)
	}
	if err := server2.Connection().Connect(); err != nil {
		t.Fatalf("Connect wire2: %v", err)
	}
	awaitLive(t, server2)

	tt := settingsTester(t, h)
	settleFrames(tt, 3)
	if err := tt.Click("About & Updates"); err != nil {
		t.Fatalf("open About: %v", err)
	}
	awaitSettings(t, tt, func() bool { return hasExactText(tt, "stable") }, "wire's stable channel shown")

	// Hold wire2's config GET so the switch happens with an empty wire2 view.
	release2 := fake2.holdRoute("GET", "/api/v1/config")
	h.d.selectServer("wire2")
	tt.Frame()
	awaitSettings(t, tt, func() bool { return fake2.getHits("/api/v1/config") > 0 }, "About starting wire2's config fetch")
	tt.Frame()

	// wire's cached doc is still in memory; About must show its loading
	// placeholder, never wire's channel (or patch it back into wire2).
	if !hasExactText(tt, "…") || hasExactText(tt, "stable") {
		t.Errorf("About did not show loading placeholder over the previous server's channel: %q", tt.Texts())
	}
	if got := fake2.postHits("/config"); got != 0 {
		t.Errorf("About patched wire2's channel unprompted: %d writes (%q)", got, fake2.postBodies("/config"))
	}

	release2(200, aboutConfigBody("cfg_cccccccccccccccccccccccccccccccc", "beta"))
	awaitSettings(t, tt, func() bool { return hasExactText(tt, "beta") }, "wire2's beta channel shown")
	settleFrames(tt, 15)
	if got := fake2.postHits("/config"); got != 0 {
		t.Errorf("About wrote wire2's channel after load: %d writes", got)
	}
	if got := h.fake.postHits("/config"); got != 0 {
		t.Errorf("About wrote wire's channel during switch: %d writes", got)
	}
}

// Invariant: About's Change channel button jumps to Config's channel row,
// where the single editable select is pre-populated with the server's
// channel, does not patch on landing, and patches exactly once per pick.
func TestAboutChangeChannelButtonJumpsToConfigEditor(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", 200, aboutConfigBody("cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "beta"))
	tt := settingsTester(t, h)
	settleFrames(tt, 3)
	if err := tt.Click("About & Updates"); err != nil {
		t.Fatalf("open About: %v", err)
	}
	awaitSettings(t, tt, func() bool { return hasExactText(tt, "beta") }, "beta channel on About")

	baseWrites := h.fake.postHits("/config")
	if err := tt.Click("Change channel"); err != nil {
		t.Fatalf("click Change channel: %v", err)
	}
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleHeading, "Config"); !ok {
		t.Fatalf("Change channel did not land on Config: %q", tt.Texts())
	}
	if !h.d.jumpActive("config.channel") {
		t.Errorf("landing on Config did not highlight config.channel (jump key %q)", h.d.settingsJumpKey)
	}
	// Pre-population + landing must not PATCH.
	awaitSettings(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleMenuButton, "beta")
		return ok
	}, "Config's channel select showing beta")
	settleFrames(tt, 10)
	if got := h.fake.postHits("/config"); got != baseWrites {
		t.Fatalf("landing on Config sent a spurious PATCH: delta %d (bodies %q)", got-baseWrites, h.fake.postBodies("/config"))
	}

	trigger, ok := tt.AccessByRole(ui.RoleMenuButton, "beta")
	if !ok {
		t.Fatal("channel select trigger disappeared")
	}
	tt.ClickAt(trigger.Bounds.X+trigger.Bounds.W/2, trigger.Bounds.Y+trigger.Bounds.H/2)
	tt.Frame()
	if err := tt.Click("stable"); err != nil {
		t.Fatalf("pick stable in Config's channel select: %v", err)
	}
	awaitSettings(t, tt, func() bool { return h.fake.postHits("/config") > baseWrites }, "one channel PATCH after pick")
	settleFrames(tt, 15)
	if got := h.fake.postHits("/config") - baseWrites; got != 1 {
		t.Errorf("one pick of stable sent %d PATCHes, want 1 (bodies %q)", got, h.fake.postBodies("/config"))
	} else if body := h.fake.lastPost("/config"); !strings.Contains(body, `"updateChannel":"stable"`) {
		t.Errorf("PATCH body = %s, want updateChannel stable", body)
	}
}

// Invariant: a failed config GET on About surfaces an inline alert and a
// Retry button, does NOT loop GETs under the frame, and recovers on Retry.
func TestAboutChannelErrorStopsRefetchAndRetryRecovers(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", 500, `{"error":{"code":"internal_error","message":"boom"}}`)
	tt := settingsTester(t, h)
	settleFrames(tt, 3)
	baseWrites := h.fake.postHits("/config")
	if err := tt.Click("About & Updates"); err != nil {
		t.Fatalf("open About: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleButton, "Retry")
		return ok
	}, "About's Retry button on config load error")

	h.d.mu.Lock()
	errText := h.d.configErr
	h.d.mu.Unlock()
	if errText == "" {
		t.Fatal("Retry button shown without configErr")
	}
	if info, ok := tt.AccessByRole(ui.RoleAlert, errText); !ok || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
		t.Errorf("About did not render a visible RoleAlert with the error %q (found=%v): %q", errText, ok, tt.Texts())
	}

	getsAtErr := h.fake.getHits("/api/v1/config")
	settleFrames(tt, 30)
	if got := h.fake.getHits("/api/v1/config"); got != getsAtErr {
		t.Errorf("About retried a failing config GET in a loop: GETs %d -> %d", getsAtErr, got)
	}
	if got := h.fake.postHits("/config") - baseWrites; got != 0 {
		t.Errorf("About sent PATCHes while failing: %d", got)
	}

	h.fake.setRoute("GET", "/api/v1/config", 200, aboutConfigBody("cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "beta"))
	if err := tt.Click("Retry"); err != nil {
		t.Fatalf("click Retry: %v", err)
	}
	awaitSettings(t, tt, func() bool { return hasExactText(tt, "beta") }, "channel value shown after Retry")
	settleFrames(tt, 5)
	if _, ok := tt.AccessByRole(ui.RoleButton, "Retry"); ok {
		t.Errorf("Retry button stayed after successful recovery: %q", tt.Texts())
	}
	if got := h.fake.postHits("/config") - baseWrites; got != 0 {
		t.Errorf("recovery sent PATCHes: %d", got)
	}
}

// Invariant: settings search has a single update-channel entry, on Config,
// in both UI languages, so a channel query never lands on a duplicate.
func TestSettingsSearchIndexesChannelOnceOnConfig(t *testing.T) {
	var enHits []clientui.SettingsSearchItem
	enTT := ui.NewTester(func(c *ui.Context) {
		enHits = clientui.MatchSettingsSearch(c, "channel")
	}, 400, 300)
	enTT.Frame()

	var zhHits []clientui.SettingsSearchItem
	zhTT := ui.NewTester(func(c *ui.Context) {
		zhHits = clientui.MatchSettingsSearch(c, "更新通道")
	}, 400, 300)
	zhTT.SetLocale("zh-Hans")
	zhTT.Frame()

	for name, hits := range map[string][]clientui.SettingsSearchItem{"en": enHits, "zh-Hans": zhHits} {
		if len(hits) != 1 {
			t.Errorf("%s search channel hits = %+v, want exactly one", name, hits)
			continue
		}
		if hits[0].Key != "config.channel" || hits[0].Category != "config" {
			t.Errorf("%s search channel hit = %+v, want config.channel on config", name, hits[0])
		}
	}
}
