package mobileui

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// The Settings tab's two-level navigation: the category list at the stack's
// bottom, one pushed page per category, and the stack's save state. The
// tests protect the invariants IA-09 (every page a title), IA-06 (back is
// predictable), and IA-10 (only navigation restores).

// openSettingsList switches to the Settings tab and waits for the category
// list.
func openSettingsList(t *testing.T, h *mobileHarness) *ui.Tester {
	t.Helper()
	tt := h.tt
	tt.Frame()
	// The Settings tab lives on the bottom bar, a root destination: the
	// switch starts from the workspace list, the way the other pages' tests
	// reach it.
	h.openWorkspacesPage()
	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("switch to settings: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Basics") && tt.HasText("About & Updates")
	}, "the settings list")
	return tt
}

// The pushed category rides the save state, so the app reopens on it; an
// unknown saved page stays closed.
func TestMobileSettingsStackPersists(t *testing.T) {
	h := newMobileHarness(t)
	tt := openSettingsList(t, h)
	if err := tt.Click("About & Updates"); err != nil {
		t.Fatalf("open the about category: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("The versions this build carries.")
	}, "the about page")
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(readSaveState(t, h.m.cfg.SaveStatePath), `"settingsPage": "about"`) {
		if time.Now().After(deadline) {
			t.Fatalf("the save state never named the pushed page: %s", readSaveState(t, h.m.cfg.SaveStatePath))
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Back clears the page from the save state again.
	if err := tt.Click("Back"); err != nil {
		t.Fatalf("back from the about page: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Basics")
	}, "the settings list")
	deadline = time.Now().Add(5 * time.Second)
	for strings.Contains(readSaveState(t, h.m.cfg.SaveStatePath), "settingsPage") {
		if time.Now().After(deadline) {
			t.Fatalf("the save state kept the closed page: %s", readSaveState(t, h.m.cfg.SaveStatePath))
		}
		time.Sleep(10 * time.Millisecond)
	}
	// An unknown saved page stays closed: the router holds no phantom entry —
	// and neither does a page this build retired.
	h.m.settingsRouter.Replace(settingsRootPath)
	h.m.syncSettingsRouter()
	h.m.mu.Lock()
	if knownSettingsCategory("workspaces-of-old") {
		t.Error("an unknown category passed the known check")
	}
	if !knownSettingsCategory("workspaces") {
		t.Error("workspaces failed the known check")
	}
	if knownSettingsCategory("config") || knownSettingsCategory("permissions") {
		t.Error("a retired category passed the known check")
	}
	h.m.mu.Unlock()
}

// The About page carries the versions and the remote-only note — no release
// channel — and reads no config for itself.
func TestMobileSettingsAboutCarriesTheFacts(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", http.StatusOK, `{"revision":"cfg_1",
		"scope":"global","sources":[],"diagnostics":[],
		"values":{"updateChannel":"beta","defaultAgent":"build"},"updated":1}`)
	tt := openSettingsList(t, h)
	getsBefore := h.fake.getHits("/api/v1/config")
	if err := tt.Click("About & Updates"); err != nil {
		t.Fatalf("open the about category: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Version")
	}, "the about page")
	if !tt.HasText("Artemis is remote-only on mobile") {
		t.Errorf("the about page lost the remote-only note: %q", tt.Texts())
	}
	for i := 0; i < 10; i++ {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	for _, gone := range []string{"beta", "stable", "Release channel"} {
		if tt.HasText(gone) {
			t.Errorf("the about page still carries %q: %q", gone, tt.Texts())
		}
	}
	if got := h.fake.getHits("/api/v1/config"); got != getsBefore {
		t.Errorf("About fetched the config for itself: GETs %d -> %d", getsBefore, got)
	}
}
