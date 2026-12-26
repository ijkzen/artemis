// The settings search's item results: a query lists the settings themselves,
// picking one lands on its page, and the exact row flashes for the window.

package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestSettingsSearchJumpsToTheSetting proves the search indexes settings,
// not just categories: "model" lists the Default model entry with its
// category, picking it lands on the Agents page where the session defaults
// live, and the row flashes while its sibling keeps the plain card fill.
func TestSettingsSearchJumpsToTheSetting(t *testing.T) {
	h := newDesktopHarness(t)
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
		if tt.HasText("Default model") && tt.HasText("Agents") && !tt.HasText("Config") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the search never listed the Default model setting on Agents: %q", tt.Texts())
		}
	}
	if err := tt.Click("Default model"); err != nil {
		t.Fatalf("pick the Default model result: %v", err)
	}

	// The jump lands on the Agents page and the dialog is gone: the page's
	// defaults card renders the server's default model trigger. The header's
	// own search button stays, so the dialog is told apart by its field.
	deadline = time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if _, open := tt.AccessByRole(ui.RoleTextField, "Search settings"); open {
			if time.Now().After(deadline) {
				t.Fatalf("the search dialog never closed after the jump: %q", tt.Texts())
			}
			continue
		}
		if hasAccessEntry(tt, "Default model: Automatic (newest available model)") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the jump never landed on the Agents page: %q", tt.Texts())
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
