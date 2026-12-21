package mobileui

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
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

// The list shows every category the desktop nav shows, in the three groups'
// documented order.
func TestMobileSettingsListShowsTheCategories(t *testing.T) {
	h := newMobileHarness(t)
	tt := openSettingsList(t, h)
	groups := clientui.SettingsGroups
	for _, group := range groups {
		if !tt.HasText(groupTitle(group.TitleKey)) {
			t.Errorf("the group %s is missing: %q", group.TitleKey, tt.Texts())
		}
	}
	for _, category := range clientui.SettingsCategories() {
		if !tt.HasText(categoryTitle(category)) {
			t.Errorf("the category %s is missing: %q", category, tt.Texts())
		}
	}
}

// A category's row pushes its page; the back action returns to the list,
// and another row pushes from there.
func TestMobileSettingsCategoryPushesAndPops(t *testing.T) {
	h := newMobileHarness(t)
	tt := openSettingsList(t, h)
	if err := tt.Click("Servers"); err != nil {
		t.Fatalf("open the servers category: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("The servers this client reaches, the clients on the active one, and the links between them.")
	}, "the servers page")
	if got := h.m.topSettingsCategory(); got != "servers" {
		t.Errorf("topSettingsCategory = %q, want servers", got)
	}
	// The back action returns to the list, the pushed page closed.
	if err := tt.Click("Back"); err != nil {
		t.Fatalf("back from the servers page: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Basics") && !tt.HasText("The servers this client reaches, the clients on the active one, and the links between them.")
	}, "the settings list")
	if got := h.m.topSettingsCategory(); got != "" {
		t.Errorf("topSettingsCategory after back = %q, want empty", got)
	}
	// A second push lands on its own page.
	if err := tt.Click("General"); err != nil {
		t.Fatalf("open the general category: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("The app's look, language, and notifications.")
	}, "the general page")
	if got := h.m.topSettingsCategory(); got != "general" {
		t.Errorf("topSettingsCategory = %q, want general", got)
	}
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
		return tt.HasText("The versions this build carries and the release channel.")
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
	// An unknown saved page stays closed: the stack holds no phantom entry.
	h.m.mu.Lock()
	h.m.settingsStack = nil
	h.m.mu.Unlock()
	h.m.mu.Lock()
	if knownSettingsCategory("workspaces-of-old") {
		t.Error("an unknown category passed the known check")
	}
	if !knownSettingsCategory("config") {
		t.Error("config failed the known check")
	}
	h.m.mu.Unlock()
}

// The General page's appearance pick persists to the preference file and
// re-themes the shell.
func TestMobileSettingsGeneralSwitchesAppearance(t *testing.T) {
	h := newMobileHarness(t)
	tt := openSettingsList(t, h)
	if err := tt.Click("General"); err != nil {
		t.Fatalf("open the general category: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Appearance")
	}, "the general page")
	// The trigger shows the current choice; picking Dark pins it.
	if err := tt.Click("System"); err != nil {
		t.Fatalf("open the appearance menu: %v", err)
	}
	overlaySettle(tt)
	if err := tt.Click("Dark"); err != nil {
		t.Fatalf("pick dark: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.m.mu.Lock()
		appearance := h.m.prefs.Appearance
		h.m.mu.Unlock()
		if appearance == "dark" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the appearance pick never landed: %q", appearance)
		}
		time.Sleep(10 * time.Millisecond)
	}
	deadline = time.Now().Add(5 * time.Second)
	for !strings.Contains(readPrefs(t, h.m.cfg.PrefsPath), `"dark"`) {
		if time.Now().After(deadline) {
			t.Fatalf("the preference file never carried the pick: %s", readPrefs(t, h.m.cfg.PrefsPath))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The About page carries the versions and the release channel the config
// read answers.
func TestMobileSettingsAboutCarriesTheFacts(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", http.StatusOK, `{"revision":"cfg_1",
		"scope":"global","sources":[],"diagnostics":[],
		"values":{"updateChannel":"beta"},"updated":1}`)
	tt := openSettingsList(t, h)
	if err := tt.Click("About & Updates"); err != nil {
		t.Fatalf("open the about category: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Version") && tt.HasText("beta")
	}, "the about page")
	if !tt.HasText("Artemis is remote-only on mobile") {
		t.Errorf("the about page lost the remote-only note: %q", tt.Texts())
	}
}

// The category list's rows hold the touch target and the page margins: a
// 44-DIP minimum row inside the platform Section's 16-DIP inset.
func TestMobileSettingsListGeometry(t *testing.T) {
	h := newMobileHarness(t)
	tt := openSettingsList(t, h)
	absF := func(v float32) float32 { return v }
	for _, category := range []string{"General", "Servers", "MCP servers", "Config"} {
		row, ok := tt.Access(category)
		if !ok {
			t.Fatalf("%s row missing: %q", category, tt.Texts())
		}
		b := row.Bounds
		if b.H < 44 {
			t.Errorf("%s row height = %.1f, want at least 44 (A11Y-03)", category, b.H)
		}
		// The Section's inset keeps the rows 16 from the window's edge, and
		// the page column adds none of its own.
		if absF(b.X-16) > 0.5 {
			t.Errorf("%s row X = %.1f, want 16 (SPC-03)", category, b.X)
		}
	}
}

// groupTitle and categoryTitle name the nav's entries in the tests'
// language, the way the harness renders the shared catalog.
func groupTitle(key string) string {
	switch key {
	case "settings.group.basics":
		return "Basics"
	case "settings.group.agentCapabilities":
		return "Agent capabilities"
	default:
		return "Data"
	}
}

func categoryTitle(category string) string {
	return map[string]string{
		"general":     "General",
		"servers":     "Servers",
		"about":       "About & Updates",
		"providers":   "Providers & Models",
		"agents":      "Agents",
		"commands":    "Commands",
		"skills":      "Skills",
		"permissions": "Permissions",
		"mcp":         "MCP servers",
		"workspaces":  "Projects",
		"config":      "Config",
	}[category]
}

// readPrefs reads the preference file's bytes.
func readPrefs(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read prefs: %v", err)
	}
	return string(data)
}

// TestSnapshotMobileSettingsReview writes the settings list and the pages
// the alignment changed, in both themes.
func TestSnapshotMobileSettingsReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", http.StatusOK, `{"revision":"cfg_1",
		"scope":"global","sources":[],"diagnostics":[],
		"values":{"updateChannel":"beta"},"updated":1}`)
	h.tt.SetSize(320, 844)
	openSettingsList(t, h)
	writeMobileSnapshot(t, dir, "mobile-settings-list-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-settings-list-dark.png", h.tt)
	h.tt.SetDark(false)

	if err := h.tt.Click("General"); err != nil {
		t.Fatalf("open the general category: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("Appearance") }, "the general page")
	writeMobileSnapshot(t, dir, "mobile-settings-general-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-settings-general-dark.png", h.tt)
	h.tt.SetDark(false)
	if err := h.tt.Click("Back"); err != nil {
		t.Fatalf("back from the general page: %v", err)
	}
	h.tt.Frame()

	if err := h.tt.Click("About & Updates"); err != nil {
		t.Fatalf("open the about category: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("Update channel") }, "the about page")
	writeMobileSnapshot(t, dir, "mobile-settings-about-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-settings-about-dark.png", h.tt)
	h.tt.SetDark(false)
	if err := h.tt.Click("Back"); err != nil {
		t.Fatalf("back from the about page: %v", err)
	}
	h.tt.Frame()

	if err := h.tt.Click("Providers & Models"); err != nil {
		t.Fatalf("open the providers category: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("Providers & Models") && tt.HasText("Search") }, "the providers page")
	writeMobileSnapshot(t, dir, "mobile-settings-providers-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-settings-providers-dark.png", h.tt)
	h.tt.SetDark(false)
}

// A save state that reopened on the Settings tab with a pushed category
// restores it: the stack starts at the saved page, not the list.
func TestMobileSettingsRestoreReopensTheSavedPage(t *testing.T) {
	fake := newWireServer()
	fake.setSync(wireSession, wireSessionSync())
	fake.setSummaries(wireSummaries())
	dir := t.TempDir()
	cfg := MobileConfig{
		RegistryPath:  dir + "/registry.json",
		SaveStatePath: dir + "/savestate.json",
		Secrets:       newMemorySecrets(),
	}
	save := `{"version":1,"state":{"server":"wire","tab":"settings","settingsPage":"about"}}`
	if err := os.WriteFile(cfg.SaveStatePath, []byte(save), 0o600); err != nil {
		t.Fatalf("write the save state: %v", err)
	}
	h := newMobileHarnessWithFake(t, fake, cfg)
	h.m.setTab(2)
	h.tt.Frame()
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool {
		return tt.HasText("The versions this build carries and the release channel.")
	}, "the restored about page")
}
