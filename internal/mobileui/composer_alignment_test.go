package mobileui

import (
	"net/http"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// /reload invalidates the composer's slash catalogs and refreshes the
// configured defaults the draft pickers resolve against.
func TestMobileReloadRefreshesSlashCatalogAndConfigDefaults(t *testing.T) {
	h := newMobileHarness(t)
	ws := wireWorkspace
	h.fake.setRoute(http.MethodGet, "/api/v1/workspaces/"+ws+"/commands", http.StatusOK,
		`{"items":[{"id":"first","description":"First command"}]}`)
	h.fake.setRoute(http.MethodGet, "/api/v1/workspaces/"+ws+"/skills", http.StatusOK, `{"items":[]}`)
	h.m.refreshCommands(clientcore.ParseID(ws))
	awaitDraft(t, h, func() bool {
		for _, c := range h.m.commandsSource() {
			if c.ID == "first" {
				return true
			}
		}
		return false
	}, "the initial command catalog")

	h.fake.setRoute(http.MethodGet, "/api/v1/workspaces/"+ws+"/commands", http.StatusOK,
		`{"items":[{"id":"second","description":"Second command"}]}`)
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK, `{"revision":"cfg_2","scope":"global",
		"sources":[],"diagnostics":[],"values":{"model":"prov/def-model","defaultAgent":"plan"},"updated":8}`)
	h.fake.setRoute(http.MethodPost, "/api/v1/config/reload", http.StatusOK, mobileWireConfigRevision)
	h.m.reloadComposerWorkspace()
	awaitDraft(t, h, func() bool {
		found := false
		for _, c := range h.m.commandsSource() {
			if c.ID == "second" {
				found = true
			}
		}
		return found && h.m.composerDefaults().defaultModel == "prov/def-model"
	}, "the refreshed commands and config defaults after /reload")
}

// Draft preselection ignores defaultAgent (Build default, never plan), uses
// defaultModel for the Build model preview, and resolves provider titles.
func TestMobileDraftDefaultsAndProviderTitleResolution(t *testing.T) {
	h := newMobileHarness(t)
	h.m.models = []ModelOption{
		{Reference: "prov/plan-model", Title: "Plan model", ProviderID: "prov"},
		{Reference: "prov/def-model", Title: "Default model", ProviderID: "prov"},
	}
	h.m.mu.Lock()
	h.m.composerConfig = map[string]composerConfigDefaults{
		h.m.activeServerID: {
			defaultModel: "prov/def-model",
			agentModels:  map[string]string{"plan": "prov/plan-model", "build": "prov/def-model"},
		},
	}
	h.m.providers = []mobileProviderRow{{id: "prov", name: "Acme AI"}}
	h.m.mu.Unlock()

	h.m.openDraft(wireWorkspace)
	if got := h.m.liveAgent(); got != "build" {
		t.Errorf("liveAgent = %q, want build ignoring defaultAgent", got)
	}
	if got := h.m.liveModel(); got != "prov/def-model" {
		t.Errorf("liveModel = %q, want the default model preview", got)
	}
	if got := h.m.providerTitle("prov"); got != "Acme AI" {
		t.Errorf("providerTitle = %q, want display name Acme AI", got)
	}
}

// Unsent session text survives switching sessions inside one workspace and
// lands in the durable composer store alongside recent models and history.
func TestMobileComposerDraftPersistsAcrossSwitchAndDisk(t *testing.T) {
	h := newMobileHarness(t)
	h.m.composer.setPrompt("half-written prompt")
	h.m.composer.acceptAttachments([]AttachedFile{{Name: "notes.md"}})

	h.m.selectSession(wireWorkspace, wireSession2)
	if got := h.m.composer.prompt(); got != "half-written prompt" {
		t.Fatalf("same-workspace session switch lost composer text: %q", got)
	}
	if len(h.m.composer.attachments) != 1 {
		t.Fatalf("same-workspace session switch lost attachments")
	}

	h.m.flushComposerDraft()
	h.m.pushRecentModel("prov/model#high")
	h.m.recordPrompt(wireWorkspace, "first prompt")
	h.m.recordPrompt(wireWorkspace, "first prompt")
	h.m.recordPrompt(wireWorkspace, "second prompt")

	disk := loadMobileComposerStore(h.m.composerStorePath)
	if disk.drafts[wireWorkspace].Text != "half-written prompt" {
		t.Errorf("disk draft = %q, want the unsent text", disk.drafts[wireWorkspace].Text)
	}
	if len(disk.recent) != 1 || disk.recent[0] != "prov/model#high" {
		t.Errorf("disk recent models = %v", disk.recent)
	}
	hist := h.m.composerHistory()
	if len(hist) != 2 || hist[0] != "first prompt" || hist[1] != "second prompt" {
		t.Errorf("history = %v, want consecutive repeat collapsed", hist)
	}
}

// Up and Down recall workspace prompt history and return to an empty draft.
func TestMobilePromptHistoryRecallsWithArrowKeys(t *testing.T) {
	h := newMobileHarness(t)
	h.m.recordPrompt(wireWorkspace, "older")
	h.m.recordPrompt(wireWorkspace, "newer")
	h.m.composer.setPlainText("")
	h.m.composer.histIndex, h.m.composer.histSeen = -1, ""

	steps := []struct {
		key  ui.Key
		want string
	}{
		{ui.KeyUp, "newer"},
		{ui.KeyUp, "older"},
		{ui.KeyUp, "older"},
		{ui.KeyDown, "newer"},
		{ui.KeyDown, ""},
	}
	for _, step := range steps {
		if !h.m.composer.onKey(step.key, 0) || h.m.composer.prompt() != step.want {
			t.Fatalf("key %v got prompt %q, want %q", step.key, h.m.composer.prompt(), step.want)
		}
	}
}
