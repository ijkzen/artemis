package ui

import (
	"os"
	"strings"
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
	overlaySettle(h.tt)
	overlaySettle(h.tt)
}

// TestModelPickerFetchesTheWorkspaceCatalog protects #71's contract: the
// picker's fetch carries the composer's workspace, so a provider declared
// only in a project's config offers its model there, while a session in a
// workspace without project config keeps listing the global catalog.
func TestModelPickerFetchesTheWorkspaceCatalog(t *testing.T) {
	h := newDesktopHarness(t)
	// The global catalog carries no local provider; the workspace's merged
	// listing does.
	h.fake.setModels(modelPickerCatalog)
	h.fake.setModelsForWorkspace(wireWorkspace, `{"models":[
		{"id":"local/qwen-test","providerID":"local","modelID":"qwen-test","name":"Local Qwen",
		 "protocol":"openai-chat","available":true,
		 "capabilities":{"tools":true,"input":["text"],"output":["text"]},
		 "limits":{"context":4096,"input":4096,"output":1024},"variants":[]}],
		"diagnostics":[]}`)
	h.d.mu.Lock()
	h.d.models = nil
	h.d.modelsTried = nil
	h.d.mu.Unlock()
	h.d.wireComposerSources()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		options := h.d.modelsSource()
		if len(options) == 1 && options[0].Reference == "local/qwen-test" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the workspace catalog never reached the picker: %+v", options)
		}
		time.Sleep(5 * time.Millisecond)
	}
	clickLabelled(t, h.tt, "Model: ")
	h.tt.Frame()
	overlaySettle(h.tt)
	overlaySettle(h.tt)
	if !h.tt.HasText("Local Qwen") {
		t.Fatalf("the project provider's model is missing from the picker: %q", h.tt.Texts())
	}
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
	// The list browses one provider: Claude Test sits behind the flyout.
	if err := h.tt.Click("Provider: openai"); err != nil {
		t.Fatalf("open the provider flyout: %v", err)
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
	if _, ok := h.tt.Find("Model picker"); !ok {
		t.Fatalf("choosing a model closed the popover")
	}
	if !h.tt.HasText("Model: Claude Test") {
		t.Errorf("the chip does not follow the choice: %q", h.tt.Texts())
	}
}

// TestDesktopProviderRowCarriesItsArrow protects the trigger's arrow: the
// framework draws no disclosure for a picker-built row, so the row paints
// its own chevron at its end — the miss that once shipped without it.
func TestDesktopProviderRowCarriesItsArrow(t *testing.T) {
	h := newDesktopHarness(t)
	openModelPicker(t, h)
	row, ok := labelledRect(h.tt, "Provider: ")
	if !ok {
		t.Fatalf("the provider row is missing: %q", h.tt.Texts())
	}
	img := h.tt.Image()
	found := false
	for y := int(row.Y) + 4; y < int(row.Y+row.H)-4 && !found; y++ {
		for x := int(row.X+row.W) - 20; x < int(row.X+row.W)-6 && !found; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if r < 40000 && g < 40000 && b < 40000 {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("the provider row carries no arrow at its end")
	}
}

// TestDesktopProviderFlyoutChecksTheViewedProvider protects the flyout's
// check: it marks the browsed provider at the row's end — the floor width
// keeps it past the name, as the reference's list does.
func TestDesktopProviderFlyoutChecksTheViewedProvider(t *testing.T) {
	h := newDesktopHarness(t)
	openModelPicker(t, h)
	if err := h.tt.Click("Provider: openai"); err != nil {
		t.Fatalf("open the provider flyout: %v", err)
	}
	h.tt.Frame()
	overlaySettle(h.tt)
	panel, ok := h.tt.Find("Model picker")
	if !ok {
		t.Fatalf("the model panel did not open: %q", h.tt.Texts())
	}
	// The check rides the flyout's first row at 8px from its edge, in the
	// reference's subtle step: its ink is the 70% foreground, visibly lighter
	// than a full-strength check. The row below, an unbrowsed provider, has
	// none. The zones anchor on the panel box: the flyout hangs 4px off its
	// left edge, its first row just inside the top.
	img := h.tt.Image()
	checkInk := func(dy int) (found, muted bool) {
		for y := int(panel.Y) + 12 + dy; y < int(panel.Y)+30+dy; y++ {
			for x := int(panel.X) - 36; x < int(panel.X)-6; x++ {
				r, g, b, _ := img.At(x, y).RGBA()
				lum := (r + g + b) / 3
				if lum < 40000 && lum > 15000 {
					found = true
				}
				if lum < 26000 {
					muted = true
				}
			}
		}
		return found, muted
	}
	found, muted := checkInk(0)
	if !found {
		t.Fatalf("the browsed provider's flyout row carries no check")
	}
	if !muted {
		t.Errorf("the check is not the reference's subtle step")
	}
	if found, _ := checkInk(32); found {
		t.Errorf("an unbrowsed provider's flyout row carries a check")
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
	// The provider flyout open: the checked browsed provider beside the
	// panel, the arrow on the trigger row.
	if err := h.tt.Click("Provider: openai"); err != nil {
		t.Fatalf("open the provider flyout: %v", err)
	}
	h.tt.Frame()
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "model-picker-flyout-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "model-picker-flyout-dark.png", h.tt)
	h.tt.SetDark(false)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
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
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "model-picker-draft-light.png", h.tt)
	// Nothing usable: the reason on each row and the provider-settings
	// shortcut below them. The popover stays open, so only the catalog
	// changes.
	loadModelCatalog(t, h, unavailableModelCatalog)
	h.tt.Frame()
	writeSnapshot(t, dir, "model-picker-unavailable-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "model-picker-unavailable-dark.png", h.tt)
	h.tt.SetDark(false)
	loadModelCatalog(t, h, `{"models":[],"diagnostics":[]}`)
	h.tt.Frame()
	writeSnapshot(t, dir, "model-picker-none-light.png", h.tt)
}

// unavailableModelCatalog is the failed-credential fixture: the provider's
// models are configured, but the server reports them unavailable because no
// stored credential resolves.
const unavailableModelCatalog = `{"models":[
	{"id":"llm-gateway/deepseek-test","providerID":"llm-gateway","modelID":"deepseek-test",
	 "name":"DeepSeek Test","protocol":"openai_chat","available":false,
	 "reason":"provider_auth_missing",
	 "capabilities":{"tools":true,"input":["text"],"output":["text"]},
	 "limits":{"context":4096,"input":4096,"output":1024},"variants":[]},
	{"id":"llm-gateway/glm-test","providerID":"llm-gateway","modelID":"glm-test",
	 "name":"GLM Test","protocol":"openai_chat","available":false,
	 "reason":"provider_auth_missing",
	 "capabilities":{"tools":true,"input":["text"],"output":["text"]},
	 "limits":{"context":4096,"input":4096,"output":1024},"variants":[]}],
	"diagnostics":[]}`

// loadModelCatalog scripts the fake's catalog and waits for the shell's fetch
// to land — an empty catalog included, which is why the wait watches the
// fetched slice rather than its length.
func loadModelCatalog(t *testing.T, h *desktopHarness, catalog string) {
	t.Helper()
	h.fake.setModels(catalog)
	h.d.mu.Lock()
	h.d.models = nil
	h.d.modelsTried = nil
	h.d.mu.Unlock()
	h.d.wireComposerSources()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.d.mu.Lock()
		landed := h.d.models != nil
		h.d.mu.Unlock()
		if landed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the model catalog never loaded")
		}
		h.tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
}

// TestDesktopModelPickerExplainsUnavailableModels protects the picker's empty
// state: a configured model the server cannot use is listed with its reason,
// never silently dropped.
func TestDesktopModelPickerExplainsUnavailableModels(t *testing.T) {
	h := newDesktopHarness(t)
	loadModelCatalog(t, h, unavailableModelCatalog)
	clickLabelled(t, h.tt, "Model: ")
	h.tt.Frame()

	if !h.tt.HasText("DeepSeek Test") || !h.tt.HasText("GLM Test") {
		t.Fatalf("the unavailable models are missing: %q", h.tt.Texts())
	}
	if !h.tt.HasText("Missing credential") {
		t.Fatalf("the row does not name the reason: %q", h.tt.Texts())
	}

	// An unavailable row is not a choice: the click leaves the chip on the
	// session's model and keeps the popover open.
	_ = h.tt.Click("GLM Test")
	h.tt.Frame()
	if _, ok := h.tt.Find("Model picker"); !ok {
		t.Fatalf("clicking an unavailable model closed the popover")
	}
	if h.tt.HasText("Model: GLM Test") {
		t.Fatalf("an unavailable model was applied")
	}
}

// TestDesktopModelPickerExplainsAnEmptyCatalog protects the no-provider case:
// the picker says there are no models at all, rather than reporting a search
// with no match.
func TestDesktopModelPickerExplainsAnEmptyCatalog(t *testing.T) {
	h := newDesktopHarness(t)
	loadModelCatalog(t, h, `{"models":[],"diagnostics":[]}`)
	clickLabelled(t, h.tt, "Model: ")
	h.tt.Frame()

	if !h.tt.HasText("No models available") {
		t.Fatalf("the empty catalog is not explained: %q", h.tt.Texts())
	}
}

// TestDesktopModelCatalogRefreshesAfterAProviderWrite protects the picker's
// freshness: a credential change alters which models are usable, so the
// catalog refetches without a restart.
func TestDesktopModelCatalogRefreshesAfterAProviderWrite(t *testing.T) {
	h := newDesktopHarness(t)
	loadModelCatalog(t, h, modelPickerCatalog)
	server, err := h.d.Core().Server("wire")
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	before := h.fake.getHits("/api/v1/models")
	h.fake.setModels(unavailableModelCatalog)

	h.d.removeProviderCredential(server, "openai")
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		h.d.mu.Lock()
		models := append([]ModelOption(nil), h.d.models...)
		h.d.mu.Unlock()
		if h.fake.getHits("/api/v1/models") == before+1 && len(models) == 2 &&
			models[0].Unavailable && models[1].Unavailable {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the catalog did not refetch after the credential write: hits %d, models %+v",
				h.fake.getHits("/api/v1/models"), models)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Opening the model picker before the catalog lands must not re-apply the
// bare model: the effort slider cannot place the stored level against an
// empty catalog, so recording the selection as synced with stop 0 would drop
// the thinking level as soon as the catalog arrived.
func TestDesktopModelPickerKeepsStoredLevelBeforeCatalogLoads(t *testing.T) {
	sync := strings.Replace(wireSessionSync(), `"model":"openai/gpt-test"`,
		`"model":"openai/gpt-test#high"`, 1)
	h := newDesktopHarnessWith(t, sync)
	clickLabelled(t, h.tt, "Model: ")
	h.tt.Frame()
	overlaySettle(h.tt)
	loadModelCatalog(t, h, modelPickerCatalog)
	h.tt.Frame()
	overlaySettle(h.tt)
	if got := h.d.composer.model; got != "" {
		t.Fatalf("the late catalog applied model %q, dropping the stored level", got)
	}
	if !hasLabelled(h.tt, "Model: GPT Test · High") {
		t.Fatalf("chip lost the stored level: %q", h.tt.Texts())
	}
}
