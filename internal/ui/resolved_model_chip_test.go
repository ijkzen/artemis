package ui

import (
	"net/http"
	"testing"
)

// TestComposerChipUsesServerResolvedModelNotLocalFirstModel protects the
// display-equals-runtime contract on the desktop chip: for a draft with no
// manual pick and no project pair, once the server resolution arrives the chip
// shows that exact model and thought level, not the local catalog's first row.
func TestComposerChipUsesServerResolvedModelNotLocalFirstModel(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute(http.MethodGet, "/api/v1/workspaces/"+wireWorkspace+"/resolved-model",
		http.StatusOK, `{"model":"openai/m-beta#high"}`)
	h.d.mu.Lock()
	h.d.models = pairSettingsModels()
	h.d.modelsGeneration++
	h.d.mu.Unlock()

	tt := h.tt
	tt.Frame()
	if err := tt.Click("New session"); err != nil {
		t.Fatalf("open new session draft: %v", err)
	}
	// Preview before the fetch resolves is Alpha Model (local first row); after
	// the server answer lands it must become Beta Model at High.
	awaitSettings(t, tt, func() bool {
		return hasAccessNamePair(tt, "Model: Beta Model · High")
	}, "the composer chip to display the server-resolved model and thought level")
}
