// The settings search's item results: a query lists the settings themselves,
// picking one lands on its page, and the exact row flashes for the window.

package ui

import (
	"net/http"
	"testing"
	"time"
)

// TestSettingsSearchJumpsToTheSetting proves the search indexes settings,
// not just categories: "model" lists the Default model entry with its
// category, picking it lands on the Config page, and the row flashes while
// its sibling keeps the plain card fill.
func TestSettingsSearchJumpsToTheSetting(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", http.StatusOK,
		`{"revision":"cfg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","scope":"global","sources":[],"diagnostics":[],"values":{},"updated":1}`)
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("open the Settings page: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Search settings"); err != nil {
		t.Fatalf("open the search dialog: %v", err)
	}
	tt.Frame()
	tt.Type("model")

	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("Default model") && tt.HasText("Config") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the search never listed the Default model setting: %q", tt.Texts())
		}
	}
	if err := tt.Click("Default model"); err != nil {
		t.Fatalf("pick the Default model result: %v", err)
	}

	// The jump lands on the Config page: the fetched revision renders.
	for {
		tt.Frame()
		if tt.HasText("cfg_0192f3a0") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the jump never landed on the config page: %q", tt.Texts())
		}
	}

	// The landed row flashes: its fill differs from the sibling row's plain
	// card surface, sampled at the same inset of each label's line.
	model, ok := tt.Find("Default model")
	if !ok {
		t.Fatalf("the model row is missing: %q", tt.Texts())
	}
	agent, ok := tt.Find("Default agent")
	if !ok {
		t.Fatalf("the agent row is missing: %q", tt.Texts())
	}
	img := tt.Image()
	highlighted := img.At(int(model.X-10), int(model.Y+model.H/2))
	plain := img.At(int(agent.X-10), int(agent.Y+agent.H/2))
	if highlighted == plain {
		t.Errorf("the jumped row does not flash against its sibling")
	}
}
