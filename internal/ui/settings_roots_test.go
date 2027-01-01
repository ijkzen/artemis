package ui

import (
	"net/http"
	"testing"
)

// TestSkillsSettingsSwitchesProjectRootFetchesAndListsRootB proves the full
// settings multi-root chain through real clicks: the folder selector shows on
// a multi-root project, choosing root B re-fetches /skill-definitions with
// root=B (not primary), and renders B's list while caching under a distinct key.
func TestSkillsSettingsSwitchesProjectRootFetchesAndListsRootB(t *testing.T) {
	h := newDesktopHarness(t)
	const rootA = "/srv/alpha-root"
	const rootB = "/srv/beta-root"
	wsJSON := `{"id":"` + wireWorkspace + `","root":"` + rootA + `","roots":[{"root":"` + rootA + `","isPrimary":true},{"root":"` + rootB + `","isPrimary":false}],` +
		`"name":"repo","revision":1,"created":5}`
	h.fake.setRouteFunc("GET", "/api/v1/workspaces", func(w http.ResponseWriter, _ *http.Request) {
		writeRawJSON(w, http.StatusOK, `{"items":[`+wsJSON+`]}`)
	})
	var seenRoots []string
	h.fake.setRouteFunc("GET", skillsPath(), func(w http.ResponseWriter, r *http.Request) {
		root := r.URL.Query().Get("root")
		seenRoots = append(seenRoots, root)
		if root == rootB {
			writeRawJSON(w, http.StatusOK, `{"items":[{"id":"skill-in-beta","name":"skill-in-beta","description":"from B","scope":"global","source":"file","enabled":true}]}`)
			return
		}
		writeRawJSON(w, http.StatusOK, `{"items":[{"id":"skill-in-alpha","name":"skill-in-alpha","description":"from A","scope":"global","source":"file","enabled":true}]}`)
	})

	// Refresh workspace list into clientcore before opening skills page.
	server, _, ok := h.d.activeServer()
	if !ok {
		t.Fatal("no server")
	}
	_ = server.RefreshLists(t.Context())

	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Skills"); err != nil {
		t.Fatalf("open Skills: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "skill-in-alpha") }, "root A skills in default user scope")
	if !tt.HasText("alpha-root") {
		t.Fatalf("folder selector missing on multi-root skills settings: %q", tt.Texts())
	}

	// Click selector trigger (shows current label alpha-root) and pick beta-root option.
	if err := tt.Click("alpha-root"); err != nil {
		t.Fatalf("click root selector trigger: %v", err)
	}
	tt.Frame()
	if err := tt.Click("beta-root"); err != nil {
		t.Fatalf("pick beta-root option: %v (texts %q)", err, tt.Texts())
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "skill-in-beta") && !textsContain(tt.Texts(), "skill-in-alpha")
	}, "root B skills replacing root A after root switch")

	// Verify server actually received root=<rootB> request and list cache keys separated.
	h.d.mu.Lock()
	prefersBeta := false
	for _, r := range seenRoots {
		if r == rootB {
			prefersBeta = true
		}
	}
	hasPrimaryKey := false
	hasRootBKey := false
	if _, ok := h.d.skillList[wireWorkspace]; ok {
		hasPrimaryKey = true
	}
	if _, ok := h.d.skillList[wireWorkspace+"\x00"+rootB]; ok {
		hasRootBKey = true
	}
	h.d.mu.Unlock()
	if !prefersBeta {
		t.Errorf("seen root query params = %v, want at least one root=B request", seenRoots)
	}
	if !hasPrimaryKey || !hasRootBKey {
		t.Errorf("list caches keys not separated per root: primary=%v rootB=%v", hasPrimaryKey, hasRootBKey)
	}
}
