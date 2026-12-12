package mobileui

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// clickModelChip opens the model sheet through the chip's accessible label,
// whatever model it currently names.
func clickModelChip(t *testing.T, tt *ui.Tester) {
	t.Helper()
	for _, text := range tt.Texts() {
		if !strings.HasPrefix(text, "Model: ") {
			continue
		}
		if err := tt.Click(text); err == nil {
			return
		}
	}
	t.Fatalf("the model chip is not clickable: %q", tt.Texts())
}

// mobileModelCatalog is the model sheet's fixture: one model with reasoning
// levels beside one without.
const mobileModelCatalog = `{"models":[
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

// loadMobileModels loads the fixture catalog into the shell.
func loadMobileModels(t *testing.T, h *mobileHarness) {
	t.Helper()
	h.fake.mu.Lock()
	h.fake.models = mobileModelCatalog
	h.fake.mu.Unlock()
	h.m.mu.Lock()
	h.m.models = nil
	h.m.modelsTried = nil
	h.m.mu.Unlock()
	h.m.wireComposerSources()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		if len(h.m.composer.modelOptions()) == 2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the model catalog never loaded")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestMobileModelPicker protects the touch picker: the chip opens a sheet
// with the catalog, a row picks the model, and the effort slider applies a
// level while the sheet stays open.
func TestMobileModelPicker(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("PATCH", "/api/v1/sessions/"+wireSession, 200,
		`{"id":"`+wireSession+`","workspaceID":"`+wireWorkspace+`","directory":"/repo",`+
			`"title":"Wire test","status":"idle","depth":0,"created":5,"updated":9,"agent":"build",`+
			`"model":"openai/gpt-test"}`)
	loadMobileModels(t, h)

	clickModelChip(t, h.tt)
	h.tt.Frame()
	if !h.tt.HasText("Search models…") {
		t.Fatalf("the model sheet did not open: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Claude Test"); err != nil {
		t.Fatalf("choose a model: %v", err)
	}
	h.tt.Frame()
	if got := h.m.composer.model; got != "anthropic/claude-test" {
		t.Fatalf("model = %q, want anthropic/claude-test", got)
	}
	if !h.tt.HasText("Search models…") {
		t.Fatalf("choosing a model closed the sheet")
	}
	// Back to the model with levels, then raise its effort to the top.
	if err := h.tt.Click("GPT Test"); err != nil {
		t.Fatalf("reselect the model: %v", err)
	}
	h.tt.Frame()
	slider, ok := h.tt.Find("Adjust reasoning effort")
	if !ok {
		t.Fatalf("the effort slider is not shown: %q", h.tt.Texts())
	}
	h.tt.ClickAt(slider.X+slider.W-2, slider.Y+slider.H/2)
	h.tt.Frame()
	if got := h.m.composer.model; got != "openai/gpt-test#high" {
		t.Fatalf("model = %q, want the highest level", got)
	}
	if body := h.fake.lastPost("/" + wireSession); !strings.Contains(body, `"model":"openai/gpt-test#high"`) {
		t.Fatalf("session update = %q, want the level reference", body)
	}
	if err := h.tt.Click("Close the model picker"); err != nil {
		t.Fatalf("close the sheet: %v", err)
	}
	h.tt.Frame()
	if h.tt.HasText("Search models…") {
		t.Fatalf("the close button did not close the sheet")
	}
}

// TestSnapshotModelPickerMobile writes the touch model sheet to a PNG for
// review. It writes nothing unless ARTEMIS_UI_SNAPSHOT names a directory.
func TestSnapshotModelPickerMobile(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newMobileHarness(t)
	loadMobileModels(t, h)
	clickModelChip(t, h.tt)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "model-sheet-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "model-sheet-dark.png", h.tt)
}
