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
			// The shared sheet measures its content over the frame it
			// opens and settles into the fit height the next: the taps
			// that follow must land on the resting layout.
			overlaySettle(tt)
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
	// The sheet browses one provider: Claude Test sits behind the drill-down.
	if err := h.tt.Click("Provider: openai"); err != nil {
		t.Fatalf("open the provider drill-down: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("anthropic"); err != nil {
		t.Fatalf("browse the provider: %v", err)
	}
	h.tt.Frame()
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
	if err := h.tt.Click("Provider: anthropic"); err != nil {
		t.Fatalf("open the provider drill-down: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("openai"); err != nil {
		t.Fatalf("browse the provider: %v", err)
	}
	h.tt.Frame()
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
	if recent := h.m.recentModels(); len(recent) == 0 || recent[0] != "openai/gpt-test#high" {
		t.Errorf("remembered selections = %v, want the level kept", recent)
	}
	// The shared sheet closes by a tap outside; its exit ghost leaves with
	// the settle.
	h.tt.FingerDown(195, 120)
	h.tt.FingerUp(195, 120)
	overlaySettle(h.tt)
	if h.tt.HasText("Search models…") {
		t.Fatalf("the tap outside did not close the sheet")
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
	overlaySettle(h.tt)
	writeMobileSnapshot(t, dir, "model-sheet-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "model-sheet-dark.png", h.tt)
	// The provider drill-down: the way back, the provider list, the check on
	// the browsed one.
	h.tt.SetDark(false)
	if err := h.tt.Click("Provider: openai"); err != nil {
		t.Fatalf("open the provider drill-down: %v", err)
	}
	h.tt.Frame()
	overlaySettle(h.tt)
	writeMobileSnapshot(t, dir, "model-sheet-providers-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "model-sheet-providers-dark.png", h.tt)
	h.tt.SetDark(false)
	if err := h.tt.Click("Back"); err != nil {
		t.Fatalf("close the drill-down: %v", err)
	}
	h.tt.Frame()
	// Nothing usable: each row names its reason. The sheet stays open, so
	// only the catalog changes.
	h.tt.SetDark(false)
	h.fake.mu.Lock()
	h.fake.models = mobileUnavailableCatalog
	h.fake.mu.Unlock()
	h.m.mu.Lock()
	h.m.models = nil
	h.m.modelsTried = nil
	h.m.mu.Unlock()
	h.m.wireComposerSources()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		if len(h.m.composer.modelOptions()) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the model catalog never loaded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "model-sheet-unavailable-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "model-sheet-unavailable-dark.png", h.tt)
}

// mobileUnavailableCatalog is the failed-credential fixture: a configured
// provider whose models the server reports as unavailable.
const mobileUnavailableCatalog = `{"models":[
	{"id":"llm-gateway/deepseek-test","providerID":"llm-gateway","modelID":"deepseek-test",
	 "name":"DeepSeek Test","protocol":"openai_chat","available":false,
	 "reason":"provider_auth_missing",
	 "capabilities":{"tools":true,"input":["text"],"output":["text"]},
	 "limits":{"context":4096,"input":4096,"output":1024},"variants":[]}],
	"diagnostics":[]}`

// TestMobileDrilldownChecksTheViewedProvider protects the drill-down's
// check: it marks the provider the panel browses — the derived view, not
// the stored browse state an outside selection resets. The session model
// names openai's provider, so the openai row carries the check at its end.
func TestMobileDrilldownChecksTheViewedProvider(t *testing.T) {
	h := newMobileHarness(t)
	loadMobileModels(t, h)
	clickModelChip(t, h.tt)
	h.tt.Frame()
	// Settle the sheet's entrance motion: the pixel reads that follow must
	// land on the resting layout, not a frame of the fade.
	overlaySettle(h.tt)
	if err := h.tt.Click("Provider: openai"); err != nil {
		t.Fatalf("open the provider drill-down: %v", err)
	}
	h.tt.Frame()
	rowBtn, ok := h.tt.AccessByRole(ui.RoleButton, "openai")
	if !ok {
		t.Fatalf("the drill-down does not list the providers: %q", h.tt.Texts())
	}
	row := rowBtn.Bounds
	img := h.tt.Image()
	found := false
	for y := int(row.Y) + 4; y < int(row.Y+row.H)-4 && !found; y++ {
		for x := int(row.X+row.W) - 24; x < int(row.X+row.W)-6 && !found; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if r < 40000 && g < 40000 && b < 40000 {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("the browsed provider's row carries no check")
	}
	// Another provider's row carries none.
	otherBtn, ok := h.tt.AccessByRole(ui.RoleButton, "anthropic")
	if !ok {
		t.Fatalf("the drill-down lost the other provider: %q", h.tt.Texts())
	}
	row = otherBtn.Bounds
	found = false
	for y := int(row.Y) + 4; y < int(row.Y+row.H)-4 && !found; y++ {
		for x := int(row.X+row.W) - 24; x < int(row.X+row.W)-6 && !found; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if r < 40000 && g < 40000 && b < 40000 {
				found = true
			}
		}
	}
	if found {
		t.Errorf("an unbrowsed provider's row carries a check")
	}
}

// TestMobileModelPickerListsUnavailableModels protects the sheet's empty
// state: the model is listed with its reason and is not a choice, and the
// shell without provider settings shows no shortcut into them.
func TestMobileModelPickerListsUnavailableModels(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.mu.Lock()
	h.fake.models = mobileUnavailableCatalog
	h.fake.mu.Unlock()
	h.m.mu.Lock()
	h.m.models = nil
	h.m.modelsTried = nil
	h.m.mu.Unlock()
	h.m.wireComposerSources()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		if len(h.m.composer.modelOptions()) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the model catalog never loaded")
		}
		time.Sleep(5 * time.Millisecond)
	}

	clickModelChip(t, h.tt)
	h.tt.Frame()
	if !h.tt.HasText("DeepSeek Test") {
		t.Fatalf("the unavailable model is missing: %q", h.tt.Texts())
	}
	if !h.tt.HasText("Missing credential") {
		t.Fatalf("the row does not name the reason: %q", h.tt.Texts())
	}
	_ = h.tt.Click("DeepSeek Test")
	h.tt.Frame()
	if !h.tt.HasText("Search models…") {
		t.Fatalf("clicking an unavailable model closed the sheet")
	}
	if got := h.m.composer.model; got == "llm-gateway/deepseek-test" {
		t.Fatalf("an unavailable model was applied")
	}
}
