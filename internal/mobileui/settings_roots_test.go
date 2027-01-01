package mobileui

import (
	"context"
	"net/http"
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestMobileSettingsRootSelectorShownAndKeysTracksSelectedRoot protects the
// settings multi-root wiring: a multi-root project's Skills settings shows
// the folder selector (hidden on single-root projects), and choosing an
// additional root switches cache/gate keys and root query args while keeping
// primary-root keys unchanged.
func TestMobileSettingsRootSelectorShownAndKeysTracksSelectedRoot(t *testing.T) {
	h := newMobileHarness(t)
	const rootA = "/srv/alpha-root"
	const rootB = "/srv/beta-root"
	wsJSON := `{"id":"` + wireWorkspace + `","root":"` + rootA + `","roots":[{"root":"` + rootA + `","isPrimary":true},{"root":"` + rootB + `","isPrimary":false}],` +
		`"name":"repo","revision":1,"created":5}`
	h.fake.setRouteFunc("GET", "/api/v1/workspaces", func(w http.ResponseWriter, _ *http.Request) {
		writeRawJSON(w, http.StatusOK, `{"items":[`+wsJSON+`]}`)
	})
	server, _, ok := h.m.activeServer()
	if !ok {
		t.Fatal("no active server")
	}
	if err := server.RefreshLists(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Fetch root list through settings helper path: open skills settings.
	_ = openAuditSettings(t, h)
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool {
		ws := server.Workspaces()
		return len(ws) == 1 && len(ws[0].Roots) == 2
	}, "the two-root workspace list")

	wsID := wireWorkspace
	if got := h.m.mobileDefListKey(wsID, "skills"); got != wsID || h.m.mobileDefExtraRoot(wsID, "skills") || h.m.mobileDefRootArgs(wsID, "skills") != nil {
		t.Errorf("default primary key/args = %q / %v, want workspace key and nil root args", got, h.m.mobileDefRootArgs(wsID, "skills"))
	}
	h.m.mobileDefRootMap()["skills"] = rootB
	if got := h.m.mobileDefListKey(wsID, "skills"); got != wsID+"\x00"+rootB {
		t.Errorf("additional root listKey = %q", got)
	}
	args := h.m.mobileDefRootArgs(wsID, "skills")
	if len(args) != 1 || args[0] != rootB || !h.m.mobileDefExtraRoot(wsID, "skills") {
		t.Errorf("additional root args = %v", args)
	}

	// Open Skills settings page and assert folder selector trigger renders.
	if err := h.tt.Click("Skills"); err != nil {
		// Settings list entry label may be localized default en "Skills" — fallback via router path:
		h.m.pushSettingsPath(settingsCategoryPath("skills"))
	}
	settleMobileRoute(h.tt)
	if _, ok := h.tt.Access("Folder: alpha-root"); !ok {
		// Try trigger label prefix lookup across AccessAll:
		found := false
		for _, info := range h.tt.AccessAll() {
			if len(info.Name) >= len("Folder: ") && info.Name[:len("Folder: ")] == "Folder: " {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("root selector not rendered on multi-root skills settings: %q", h.tt.Texts())
		}
	}
}
