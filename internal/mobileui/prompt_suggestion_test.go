package mobileui

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func mobileIdlePromptPredictionSync(t *testing.T) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(wireSessionSync()), &m); err != nil {
		t.Fatalf("unmarshal sync: %v", err)
	}
	delete(m, "streaming")
	delete(m, "execution")
	m["watermark"] = 100
	if msgs, ok := m["messages"].([]any); ok && len(msgs) >= 2 {
		m["messages"] = msgs[:2]
	}
	m["inbox"] = []any{}
	if s, ok := m["session"].(map[string]any); ok {
		s["status"] = "idle"
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestMobilePromptSuggestionChipTapFillsWithoutSending protects the mobile
// touch path end to end over the wire fake: an idle session shows the ghost
// placeholder and the suggestion chip; tapping the chip fills the draft
// without posting a prompt, and once non-empty the chip disappears.
func TestMobilePromptSuggestionChipTapFillsWithoutSending(t *testing.T) {
	h := newMobileHarnessSync(t, mobileIdlePromptPredictionSync(t), "")
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		`{"revision":"cfg_mob_pp_1","scope":"global","sources":[],"diagnostics":[],"values":{"promptPrediction":true},"updated":1}`)
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/prompt-prediction", http.StatusOK,
		`{"decision":"show","candidates":[{"text":"run the tests","confidence":0.95}],"topConfidence":0.95}`)
	h.m.refreshConfigValues()

	tt := h.tt
	deadline := time.Now().Add(10 * time.Second)
	chipFound := false
	for time.Now().Before(deadline) {
		tt.Frame()
		if info, ok := tt.AccessByRole(ui.RoleButton, "run the tests"); ok {
			chipFound = true
			tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !chipFound {
		t.Fatalf("suggestion chip never appeared: %q", tt.Texts())
	}
	tt.Frame()

	if got := h.m.composer.prompt(); got != "run the tests" {
		t.Fatalf("draft after chip tap = %q, want run the tests", got)
	}
	if got := h.fake.postHits("/prompt"); got != 0 {
		t.Fatalf("chip tap sent %d prompts, want 0", got)
	}
	if got := h.fake.postHits("/prompt-prediction"); got != 1 {
		t.Fatalf("prediction POSTs = %d, want 1", got)
	}
	// Chip disappears when the draft is non-empty.
	tt.Frame()
	if info, ok := tt.AccessByRole(ui.RoleButton, "run the tests"); ok {
		// Chip label equals text only while shown; editor also has text value
		// "run the tests" as textField role, not RoleButton.
		t.Fatalf("suggestion chip still visible on non-empty draft: %+v", info)
	}
}

// TestMobilePromptSuggestionDisabledByConfig proves promptPrediction=false
// keeps both ghost placeholder and chip away and fires zero prediction POSTs.
func TestMobilePromptSuggestionDisabledByConfig(t *testing.T) {
	h := newMobileHarnessSync(t, mobileIdlePromptPredictionSync(t), "")
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		`{"revision":"cfg_mob_pp_off","scope":"global","sources":[],"diagnostics":[],"values":{"promptPrediction":false},"updated":1}`)
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/prompt-prediction", http.StatusOK,
		`{"decision":"show","candidates":[{"text":"should not appear","confidence":0.95}],"topConfidence":0.95}`)
	h.m.refreshConfigValues()

	tt := h.tt
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if h.m.composerDefaults().promptPrediction != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	tt.Frame()
	tt.Frame()
	if got := h.fake.postHits("/prompt-prediction"); got != 0 {
		t.Fatalf("prediction POSTs with disabled config = %d, want 0", got)
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "should not appear"); ok {
		t.Fatal("suggestion chip rendered despite disabled config")
	}
	if ed := mobileEditorAccess(tt); ed.Placeholder == "should not appear" {
		t.Fatal("ghost placeholder rendered despite disabled config")
	}
}

func mobileEditorAccess(tt *ui.Tester) ui.AccessInfo {
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleTextField {
			return info
		}
	}
	return ui.AccessInfo{}
}

// TestMobilePromptSuggestionSettingsSwitchPatchesConfig proves the mobile
// Agents defaults card's prompt prediction switch writes promptPrediction
// through PATCH /config and updates the cached default on settle.
func TestMobilePromptSuggestionSettingsSwitchPatchesConfig(t *testing.T) {
	h := newMobileHarnessSync(t, mobileIdlePromptPredictionSync(t), "")
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		`{"revision":"cfg_mob_sw_on","scope":"global","sources":[],"diagnostics":[],"values":{"promptPrediction":true},"updated":1}`)
	loadMobileConfigDefaults(t, h)

	tt := openSettingsList(t, h)
	if err := tt.Click("Agents"); err != nil {
		t.Fatalf("open mobile Agents settings: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		_, ok := mobileAccessInfo(tt, ui.RoleSwitch, "Prompt prediction")
		return ok
	}, "Prompt prediction switch")

	h.fake.setRoute(http.MethodPatch, "/api/v1/config", http.StatusOK,
		`{"revision":"cfg_mob_sw_off","scope":"global","sources":[],"diagnostics":[],"values":{"promptPrediction":false},"updated":1}`)
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		`{"revision":"cfg_mob_sw_off","scope":"global","sources":[],"diagnostics":[],"values":{"promptPrediction":false},"updated":1}`)
	for i := 0; i < 20; i++ {
		tt.Advance(50 * time.Millisecond)
		tt.Frame()
	}
	info, ok := mobileAccessInfo(tt, ui.RoleSwitch, "Prompt prediction")
	if !ok {
		t.Fatal("switch missing after router transition settle")
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return strings.Contains(strings.ReplaceAll(h.fake.lastPost("/config"), " ", ""), `"promptPrediction":false`)
	}, "mobile promptPrediction false PATCH")
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		d := h.m.composerDefaults()
		return d.promptPrediction != nil && !*d.promptPrediction
	}, "mobile cached promptPrediction updated to false")
}
