package ui

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func idlePromptPredictionSync(t *testing.T) string {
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

func promptPredictionConfigBody(revision string, enabled bool) string {
	b := "false"
	if enabled {
		b = "true"
	}
	return `{"revision":"` + revision + `","scope":"global","sources":[],"diagnostics":[],"values":{"promptPrediction":` + b + `},"updated":1}`
}

func awaitPromptPredictionUI(t *testing.T, tt *ui.Tester, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("prompt prediction condition timed out: %s (%q)", what, tt.Texts())
		}
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
}

// TestDesktopPromptSuggestionGhostTabAndEnterFlow protects the desktop
// next-prompt suggestion end to end over the shell: idle session renders the
// server prediction as editor placeholder grey text with one POST request,
// Tab fills it into the draft without sending, typing was not needed, and a
// following Enter sends it as a real prompt.
func TestDesktopPromptSuggestionGhostTabAndEnterFlow(t *testing.T) {
	summaries := `{"items":[{"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo","title":"Wire test","status":"idle","depth":0,"created":5,"updated":9}]}`
	h := newDesktopHarnessFull(t, idlePromptPredictionSync(t), "", summaries)
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK, promptPredictionConfigBody("cfg_pp_on_1", true))
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/prompt-prediction", http.StatusOK,
		`{"decision":"show","candidates":[{"text":"run the tests","confidence":0.95}],"topConfidence":0.95}`)
	h.d.refreshConfigValues()

	tt := h.tt
	awaitPromptPredictionUI(t, tt, func() bool {
		return composerEditor(t, tt).Placeholder == "run the tests"
	}, "placeholder ghost text")
	tt.Frame()
	tt.Frame()
	if got := h.fake.postHits("/prompt-prediction"); got != 1 {
		t.Fatalf("prediction POSTs = %d, want exactly 1 (no per-frame refetch)", got)
	}
	if h.fake.postHits("/prompt") != 0 {
		t.Fatal("prediction display sent a prompt")
	}

	// Unaccepted Enter on an empty draft must NOT send the ghost suggestion.
	tt.Frame()
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if h.fake.postHits("/prompt") != 0 || h.d.composer.prompt() != "" {
		t.Fatalf("unaccepted Enter sent suggestion: posts=%d draft=%q", h.fake.postHits("/prompt"), h.d.composer.prompt())
	}

	// Tab accepts into the draft without sending.
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if got := h.d.composer.prompt(); got != "run the tests" {
		t.Fatalf("draft after Tab = %q, want %q", got, "run the tests")
	}
	if h.fake.postHits("/prompt") != 0 {
		t.Fatal("Tab acceptance posted a prompt to the server")
	}
	// Ghost placeholder is gone once draft is non-empty.
	if got := composerEditor(t, tt).Placeholder; got == "run the tests" {
		t.Errorf("placeholder still shows suggestion on non-empty draft: %q", got)
	}

	// Enter now sends the accepted draft as a normal user prompt.
	tt.Key(0, ui.KeyEnter)
	awaitPromptPredictionUI(t, tt, func() bool { return h.fake.postHits("/prompt") == 1 }, "accepted prompt POST")
	if body := h.fake.lastPost("/prompt"); !strings.Contains(body, "run the tests") {
		t.Fatalf("POST /prompt body = %s, want run the tests", body)
	}
}

// TestDesktopPromptSuggestionTypingAndSwitchOff protects dismissal on typing
// and the Agents-page switch's real PATCH write and config-driven off state.
func TestDesktopPromptSuggestionTypingDismissal(t *testing.T) {
	summaries := `{"items":[{"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo","title":"Wire test","status":"idle","depth":0,"created":5,"updated":9}]}`
	h := newDesktopHarnessFull(t, idlePromptPredictionSync(t), "", summaries)
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK, promptPredictionConfigBody("cfg_pp_on_2", true))
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/prompt-prediction", http.StatusOK,
		`{"decision":"show","candidates":[{"text":"commit this","confidence":0.9}],"topConfidence":0.9}`)
	h.d.refreshConfigValues()

	tt := h.tt
	awaitPromptPredictionUI(t, tt, func() bool {
		return composerEditor(t, tt).Placeholder == "commit this"
	}, "placeholder suggestion")
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type("my own draft")
	tt.Frame()
	if got := h.d.composer.prompt(); got != "my own draft" {
		t.Fatalf("typed draft = %q", got)
	}
	if got := composerEditor(t, tt).Placeholder; got == "commit this" {
		t.Errorf("ghost text shown over non-empty draft: %q", got)
	}
	// Tab on a non-empty draft never overwrites user words with suggestion.
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if got := h.d.composer.prompt(); got != "my own draft" {
		t.Fatalf("Tab on non-empty draft replaced user text: %q", got)
	}

}

func TestDesktopPromptSuggestionSettingsSwitch(t *testing.T) {
	summaries := `{"items":[{"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo","title":"Wire test","status":"idle","depth":0,"created":5,"updated":9}]}`
	h := newDesktopHarnessFull(t, idlePromptPredictionSync(t), "", summaries)
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK, promptPredictionConfigBody("cfg_pp_on_3", true))
	h.d.refreshConfigValues()
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Agents"); err != nil {
		t.Fatalf("open Agents settings: %v", err)
	}
	awaitPromptPredictionUI(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleSwitch, "Prompt prediction")
		return ok
	}, "Prompt prediction switch")

	h.fake.setRoute(http.MethodPatch, "/api/v1/config", http.StatusOK, promptPredictionConfigBody("cfg_pp_off_3", false))
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK, promptPredictionConfigBody("cfg_pp_off_3", false))
	// Advance the test clock so the settings page's spring entrance settles
	// before reading click coordinates (Frame alone never advances springs).
	for i := 0; i < 20; i++ {
		tt.Advance(50 * time.Millisecond)
		tt.Frame()
	}
	info, ok := tt.AccessByRole(ui.RoleSwitch, "Prompt prediction")
	if !ok {
		t.Fatal("switch missing after entrance settle")
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	awaitPromptPredictionUI(t, tt, func() bool {
		b := strings.ReplaceAll(h.fake.lastPost("/config"), " ", "")
		return strings.Contains(b, `"promptPrediction":false`)
	}, "promptPrediction false PATCH body")
	awaitPromptPredictionUI(t, tt, func() bool {
		return h.d.configPromptPrediction != nil && !*h.d.configPromptPrediction
	}, "cached configPromptPrediction updated to false")
}
