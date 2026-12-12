package ui

import (
	"os"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// modelPickerCatalog is the picker fixture: two models, the selected one
// offering two reasoning levels.
const modelPickerCatalog = `{"models":[
	{"id":"openai/gpt-test","providerID":"openai","modelID":"gpt-test","name":"GPT Test",
	 "protocol":"openai_chat","available":true,
	 "capabilities":{"tools":true,"input":["text"],"output":["text"]},
	 "limits":{"context":4096,"input":4096,"output":1024},
	 "variants":[{"id":"low","settings":{"reasoningEffort":"low"}},
	             {"id":"high","settings":{"reasoningEffort":"high"}}]},
	{"id":"anthropic/claude-test","providerID":"anthropic","modelID":"claude-test","name":"Claude Test",
	 "protocol":"anthropic-messages","available":true,
	 "capabilities":{"tools":true,"input":["text"],"output":["text"]},
	 "limits":{"context":4096,"input":4096,"output":1024},"variants":[]}],
	"diagnostics":[]}`

// openModelPicker loads the fixture catalog and opens the picker on the
// session's model.
func openModelPicker(t *testing.T, h *desktopHarness) {
	t.Helper()
	h.fake.setModels(modelPickerCatalog)
	h.d.mu.Lock()
	h.d.models = nil
	h.d.modelsTried = nil
	h.d.mu.Unlock()
	h.d.wireComposerSources()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		if len(h.d.modelsSource()) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the model catalog never loaded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	clickLabelled(t, h.tt, "Model: ")
	h.tt.Frame()
}

// TestDesktopModelPickerAnchorsToChip protects the popover's placement: it
// lines up with the chip's end, keeps a 4-DIP gap, and stays in the window.
func TestDesktopModelPickerAnchorsToChip(t *testing.T) {
	h := newDesktopHarness(t)
	openModelPicker(t, h)
	panel, ok := h.tt.Find("Model picker")
	if !ok {
		t.Fatalf("the model popover did not open: %q", h.tt.Texts())
	}
	chip, ok := labelledRect(h.tt, "Model: ")
	if !ok {
		t.Fatalf("the model chip is not labelled")
	}
	if panel.W != 288 {
		t.Errorf("panel width = %v, want 288", panel.W)
	}
	if got, want := panel.X+panel.W, chip.X+chip.W; got != want {
		t.Errorf("panel end = %v, want the chip's end %v", got, want)
	}
	if panel.Y+panel.H <= chip.Y {
		if gap := chip.Y - (panel.Y + panel.H); gap != 4 {
			t.Errorf("gap above the chip = %v, want 4", gap)
		}
	} else if gap := panel.Y - (chip.Y + chip.H); gap != 4 {
		t.Errorf("gap below the chip = %v, want 4", gap)
	}
}

// TestDesktopModelPickerSearchesAndStaysOpen protects the reference's
// interaction: the search filters the list, and choosing a model keeps the
// popover open for its effort slider.
func TestDesktopModelPickerSearchesAndStaysOpen(t *testing.T) {
	h := newDesktopHarness(t)
	openModelPicker(t, h)
	if err := h.tt.Click("Search models…"); err != nil {
		t.Fatalf("focus the search: %v", err)
	}
	h.tt.Type("nothing-matches")
	h.tt.Frame()
	if !h.tt.HasText("No matching models") {
		t.Fatalf("the empty search does not say so: %q", h.tt.Texts())
	}
	for range len("nothing-matches") {
		h.tt.Key(0, ui.KeyBackspace)
	}
	h.tt.Frame()
	if err := h.tt.Click("Claude Test"); err != nil {
		t.Fatalf("choose a model: %v", err)
	}
	h.tt.Frame()
	if _, ok := h.tt.Find("Model picker"); !ok {
		t.Fatalf("choosing a model closed the popover")
	}
	if !h.tt.HasText("Model: Claude Test") {
		t.Errorf("the chip does not follow the choice: %q", h.tt.Texts())
	}
}

// TestSnapshotModelPicker writes the model popover to PNGs for a human or
// agent to review. It writes nothing unless ARTEMIS_UI_SNAPSHOT names a
// directory.
func TestSnapshotModelPicker(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newDesktopHarness(t)
	openModelPicker(t, h)
	writeSnapshot(t, dir, "model-picker-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "model-picker-dark.png", h.tt)
	// The effort slider at its highest stop: the chip names the level.
	slider, ok := h.tt.Find("Adjust reasoning effort")
	if !ok {
		t.Fatalf("the effort slider is not shown")
	}
	h.tt.ClickAt(slider.X+slider.W-2, slider.Y+slider.H/2)
	h.tt.Frame()
	writeSnapshot(t, dir, "model-picker-level-dark.png", h.tt)
	h.tt.SetDark(false)
	h.tt.Frame()
	writeSnapshot(t, dir, "model-picker-level-light.png", h.tt)
	// The draft page centers the composer, so the popover has room below the
	// chip and opens downward there.
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	h.tt.Frame()
	clickLabelled(t, h.tt, "Model: ")
	h.tt.Frame()
	writeSnapshot(t, dir, "model-picker-draft-light.png", h.tt)
}
