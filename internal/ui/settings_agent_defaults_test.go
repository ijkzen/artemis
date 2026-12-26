package ui

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// Not t.Parallel(): every desktopHarness test in this package shares
// package-level state (e.g. notifyLogPath).
//
// The Agents page's defaults card carries only the default model — the
// default agent select is gone and defaultAgent in config is ignored. The
// model picker is picked, never typed; one pick is one PATCH; a refused
// write comes back as the card's error and resyncs the control.

const defaultsAutoModel = "Automatic (newest available model)"

// defaultsConfigBody is the fake's redacted config: the session defaults and
// nothing else the card reads. An empty model is omitted, as the server's
// resolution omits an unset one.
func defaultsConfigBody(revision, model, defaultAgent string) string {
	values := `"defaultAgent":"` + defaultAgent + `"`
	if model != "" {
		values = `"model":"` + model + `",` + values
	}
	return `{"revision":"` + revision + `","scope":"global","sources":[],"diagnostics":[],"values":{` + values + `},"updated":1}`
}

// openAgentsDefaults serves the agents listing, the model catalog, and the
// config defaults (with defaultAgent scripted so tests can prove it is
// ignored), opens the Agents page, and waits for its default model trigger.
func openAgentsDefaults(t *testing.T, h *desktopHarness, listing, listingText, model, defaultAgent string) *ui.Tester {
	t.Helper()
	h.fake.setRoute(http.MethodGet, agentsPath(), http.StatusOK, listing)
	loadModelCatalog(t, h, pairSettingsCatalog)
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		defaultsConfigBody("cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", model, defaultAgent))
	// Read the scripted config explicitly: the attach read may already have
	// completed at the revision the card compares against.
	h.d.refreshConfigValues()
	if !awaitConfigDefaults(h, model) {
		t.Fatalf("the scripted config model %q never landed", model)
	}
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Agents"); err != nil {
		t.Fatalf("click the Agents category: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), listingText) }, "the agents listing")
	want := defaultModelTriggerLabel(model)
	awaitSettings(t, tt, func() bool {
		return hasAccessNamePair(tt, want)
	}, "the defaults card showing the server's default model")
	return tt
}

func defaultModelTriggerLabel(model string) string {
	switch model {
	case "":
		return "Default model: " + defaultsAutoModel
	case "openai/m-alpha":
		return "Default model: Alpha Model"
	case "openai/m-beta":
		return "Default model: Beta Model"
	}
	return "Default model: " + model
}

func accessInfoNamed(tt *ui.Tester, name string) (ui.AccessInfo, bool) {
	for _, info := range tt.AccessAll() {
		if info.Name == name && info.Bounds.W > 0 {
			return info, true
		}
	}
	return ui.AccessInfo{}, false
}

// awaitConfigDefaults waits for the composer's config defaults to read the
// given pair, through the UI thread.
func awaitConfigDefaults(h *desktopHarness, wantModel string) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		gotModel := ""
		h.d.onMain(func() { gotModel = h.d.configDefaultModel })
		if gotModel == wantModel {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// hasAlertContaining reports whether a visible alert's text carries reason:
// the transport prefixes the server's message with its own wording.
func hasAlertContaining(tt *ui.Tester, reason string) bool {
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleAlert && info.Bounds.H > 0 && strings.Contains(info.Name, reason) {
			return true
		}
	}
	return false
}

// Invariant: the Agents defaults card has no default agent selector at all
// (even with defaultAgent=plan on the server), and only the default model
// picker remains — on a single undivided row with no typed text fields.
func TestAgentsCardOmitsDefaultAgentSelector(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsDefaults(t, h, agentsWireList(),
		"The default agent. Executes tools based on configured permissions.", "", "plan")

	if _, ok := tt.Find("Default agent"); ok {
		t.Errorf("the Default agent row is still rendered: %q", tt.Texts())
	}
	for _, info := range tt.AccessAll() {
		if strings.HasPrefix(info.Name, "Default agent") {
			t.Errorf("an agent default control is still accessible: %+v", info)
		}
	}
	for _, name := range []string{"Default agent", "Default model"} {
		if _, ok := tt.AccessByRole(ui.RoleTextField, name); ok {
			t.Errorf("the defaults card still takes %q as typed text: %q", name, tt.Texts())
		}
	}
	if _, ok := accessInfoNamed(tt, defaultModelTriggerLabel("")); !ok {
		t.Errorf("the default model picker is missing: %q", tt.Texts())
	}
	if h.fake.postHits("/config") != 0 {
		t.Errorf("rendering the card wrote config: %q", h.fake.postBodies("/config"))
	}
}

// Invariant: the default model is the shared model + thought-level picker —
// a pick patches the bare reference, a slider stop the pair reference, and
// the clear row an empty model — and the composer's default follows the
// server's answer after each write.
func TestAgentsDefaultModelPatchesPairsAndClears(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute(http.MethodPatch, "/api/v1/config", http.StatusOK,
		defaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "", "build"))
	tt := openAgentsDefaults(t, h, pairSettingsAgentsJSON("", ""), "Build pair row description", "", "Build")

	clickAccessNamePair(t, tt, "Default model: "+defaultsAutoModel)
	overlaySettle(tt)
	overlaySettle(tt)
	if _, ok := tt.Find("Default model picker"); !ok {
		t.Fatalf("the default model popover did not open: %q", tt.Texts())
	}
	if !hasAccessNamePair(tt, defaultsAutoModel) {
		t.Fatalf("the default model popover is missing its clear row: %q", tt.Texts())
	}

	// The fake's GET answers statically and each completed write refetches at
	// once, so the server's answer is in place before every choice.
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		defaultsConfigBody("cfg_cccccccccccccccccccccccccccccccc", "openai/m-alpha", "build"))
	clickAccessNamePair(t, tt, "Alpha Model")
	awaitSettings(t, tt, func() bool { return h.fake.postHits("/config") == 1 }, "the model PATCH")
	if body := h.fake.lastPost("/config"); !strings.Contains(body, `"model":"openai/m-alpha"`) {
		t.Errorf("model pick PATCH = %s, want openai/m-alpha", body)
	}
	awaitSettings(t, tt, func() bool { return awaitConfigDefaults(h, "openai/m-alpha") },
		"the composer's default model")

	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		defaultsConfigBody("cfg_dddddddddddddddddddddddddddddddd", "openai/m-alpha#high", "build"))
	pressPairSliderAt(t, tt, 0.999)
	awaitSettings(t, tt, func() bool { return h.fake.postHits("/config") == 2 }, "the slider's PATCH")
	if body := h.fake.lastPost("/config"); !strings.Contains(body, `"model":"openai/m-alpha#high"`) {
		t.Errorf("slider PATCH = %s, want the pair openai/m-alpha#high", body)
	}
	awaitSettings(t, tt, func() bool { return awaitConfigDefaults(h, "openai/m-alpha#high") },
		"the composer's default pair")

	// The clear row leaves the choice to the server's catalog: an empty model.
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		defaultsConfigBody("cfg_eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", "", "build"))
	clickAccessNamePair(t, tt, defaultsAutoModel)
	awaitSettings(t, tt, func() bool { return h.fake.postHits("/config") == 3 }, "the clear row's PATCH")
	if body := h.fake.lastPost("/config"); !strings.Contains(body, `"model":""`) {
		t.Errorf("clear PATCH = %s, want an empty model", body)
	}
	awaitSettings(t, tt, func() bool { return awaitConfigDefaults(h, "") }, "the cleared default model")
	settleFrames(tt, 10)
	if got := h.fake.postHits("/config"); got != 3 {
		t.Errorf("three choices sent %d PATCHes, want 3 (%q)", got, h.fake.postBodies("/config"))
	}
}

// Invariant: a refused default write shows the card's error and rolls the
// control back to the server's value, and the status line's arrival and
// departure never move the controls (a shift makes the next click miss).
func TestAgentsDefaultRefusedWriteRollsBackWithoutShiftingControls(t *testing.T) {
	h := newDesktopHarness(t)
	const reason = "model rejected by server"
	h.fake.setRoute(http.MethodPatch, "/api/v1/config", http.StatusBadRequest,
		`{"error":{"type":"invalid_request","code":"config_invalid","message":"`+reason+`"}}`)
	// The server keeps refusing and keeps answering m-alpha: the pick must
	// roll back to it.
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		defaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "openai/m-alpha", "plan"))
	tt := openAgentsDefaults(t, h, pairSettingsAgentsJSON("", ""), "Build pair row description",
		"openai/m-alpha", "plan")

	before, ok := accessInfoNamed(tt, "Default model: Alpha Model")
	if !ok {
		t.Fatalf("no default model trigger: %q", tt.Texts())
	}
	clickAccessNamePair(t, tt, "Default model: Alpha Model")
	overlaySettle(tt)
	overlaySettle(tt)
	clickAccessNamePair(t, tt, "Beta Model")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	awaitSettings(t, tt, func() bool { return hasAlertContaining(tt, reason) }, "the refused write's error")
	awaitSettings(t, tt, func() bool {
		_, ok := accessInfoNamed(tt, "Default model: Alpha Model")
		return ok
	}, "the trigger rolled back to the server's value")
	if _, ok := accessInfoNamed(tt, "Default model: Beta Model"); ok {
		t.Errorf("the trigger still shows the refused pick: %q", tt.Texts())
	}
	rolled, _ := accessInfoNamed(tt, "Default model: Alpha Model")
	if rolled.Bounds.Y != before.Bounds.Y {
		t.Errorf("the error line shifted the controls: before=%.1f with error=%.1f", before.Bounds.Y, rolled.Bounds.Y)
	}
}

// Invariant: an absent config value clears its default, so clearing the
// default model on the server empties the composer's rung instead of
// leaving the previous model behind.
func TestRefreshConfigValuesClearsAnAbsentDefaultModel(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		defaultsConfigBody("cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "openai/m-alpha#high", "plan"))
	h.d.refreshConfigValues()
	if !awaitConfigDefaults(h, "openai/m-alpha#high") {
		t.Fatal("the first fetch did not land the configured defaults")
	}

	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		defaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "", "build"))
	h.d.refreshConfigValues()
	if !awaitConfigDefaults(h, "") {
		t.Fatal("clearing the default model left the previous model in the composer's rung")
	}
}

// Invariant: the transport patch helper carries exactly the given value to
// PATCH /api/v1/config (kept for clientkit callers; the card no longer sends defaultAgent).
func TestAgentsDefaultsPatchSendsOnlyTheGivenValues(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute(http.MethodPatch, "/api/v1/config", http.StatusOK,
		defaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "", "plan"))
	server, _, ok := h.d.activeServer()
	if !ok {
		t.Fatal("no active server")
	}
	agent := "plan"
	h.d.patchConfigDefaults(server, clientkit.ConfigPatchValues{DefaultAgent: &agent})
	model := "openai/m-alpha#high"
	h.d.patchConfigDefaults(server, clientkit.ConfigPatchValues{Model: &model})
	awaitSettings(t, h.tt, func() bool { return h.fake.postHits("/config") == 2 }, "both default PATCHes")
	// The two writes race each other to the server, so each is found by what
	// it carries, and must carry nothing else.
	var agentBody, modelBody string
	for _, body := range h.fake.postBodies("/config") {
		switch {
		case strings.Contains(body, `"defaultAgent"`):
			agentBody = body
		case strings.Contains(body, `"model"`):
			modelBody = body
		}
	}
	if agentBody != `{"defaultAgent":"plan"}` {
		t.Errorf("default agent PATCH = %s, want the default agent alone", agentBody)
	}
	if modelBody != `{"model":"openai/m-alpha#high"}` {
		t.Errorf("default model PATCH = %s, want the model alone", modelBody)
	}
}

// Invariant: About shows versions only — it neither fetches config for
// itself nor offers a release channel — and the settings search no longer
// lands on the retired config and permissions entries in either language.
func TestAboutAndSearchCarryNoRetiredConfigEntries(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		defaultsConfigBody("cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "", "build"))
	tt := settingsTester(t, h)
	settleFrames(tt, 5)
	getsBefore := h.fake.getHits("/api/v1/config")
	if err := tt.Click("About & Updates"); err != nil {
		t.Fatalf("open About: %v", err)
	}
	awaitSettings(t, tt, func() bool { return hasAccessEntry(tt, "Protocol") }, "the versions card")
	settleFrames(tt, 15)
	if got := h.fake.getHits("/api/v1/config"); got != getsBefore {
		t.Errorf("About fetched the config for itself: GETs %d -> %d", getsBefore, got)
	}
	if got := h.fake.postHits("/config"); got != 0 {
		t.Errorf("About wrote config: %d PATCHes", got)
	}
	for _, gone := range []string{"Change channel", "stable", "beta", "Release channel"} {
		if hasAccessEntry(tt, gone) || hasAccessPrefix(tt, gone) {
			t.Errorf("About still carries %q: %q", gone, tt.Texts())
		}
	}
	for _, category := range []string{"Config", "Permissions"} {
		if err := tt.Click(category); err == nil {
			t.Errorf("the retired %q category is still in the navigation", category)
		}
	}

	searches := []struct {
		locale, query string
		wantKey       string
	}{
		{locale: "en", query: "channel"},
		{locale: "zh-Hans", query: "更新通道"},
		{locale: "en", query: "stable"},
		{locale: "en", query: "saved permission"},
		{locale: "zh-Hans", query: "权限"},
		{locale: "en", query: "default agent"},
		{locale: "zh-Hans", query: "默认智能体"},
		{locale: "en", query: "default model", wantKey: "agents.defaultModel"},
		{locale: "zh-Hans", query: "默认模型", wantKey: "agents.defaultModel"},
	}
	for _, search := range searches {
		var hits []clientui.SettingsSearchItem
		stt := ui.NewTester(func(c *ui.Context) {
			hits = clientui.MatchSettingsSearch(c, search.query)
		}, 400, 300)
		stt.SetLocale(search.locale)
		stt.Frame()
		if search.wantKey == "" {
			if len(hits) != 0 {
				t.Errorf("%s search %q = %+v, want no hits", search.locale, search.query, hits)
			}
			continue
		}
		if len(hits) != 1 || hits[0].Key != search.wantKey || hits[0].Category != "agents" {
			t.Errorf("%s search %q = %+v, want exactly %s on agents", search.locale, search.query, hits, search.wantKey)
		}
	}
}
