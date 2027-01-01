package ui

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

func fileContentBody(t *testing.T, text string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"path": "tracked.txt", "size": len(text), "text": text})
	if err != nil {
		t.Fatalf("marshal file body: %v", err)
	}
	return string(raw)
}

func codeEditorVisible(tt *ui.Tester, label string) bool {
	ed, ok := tt.AccessByRole(ui.RoleTextField, label)
	return ok && ed.Bounds.W > 50 && ed.Bounds.H > 50
}

func workspaceTabTextIs(d *Desktop, rel, want string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, tab := range d.paneFiles {
		if tab.path == rel {
			return tab.loaded && tab.text == want && tab.edState != nil && tab.edState.Buffer.String() == want
		}
	}
	return false
}

func countSidepaneTabs(tabs []string, kind string) int {
	n := 0
	for _, tab := range tabs {
		if tab == kind {
			n++
		}
	}
	return n
}

// Server workspace roots may use the other OS's path convention (a POSIX root
// on a Windows client, or a Windows root on a Unix client); both spellings
// normalize to the same slash-separated relative path used as the tab key.
func TestWorkspaceRelativePathNormalizesCrossOSRoots(t *testing.T) {
	t.Parallel()
	cases := []struct{ root, in, want string }{
		{"/repo", "/repo/tracked.txt", "tracked.txt"},
		{"/repo", "src/./main.go", "src/main.go"},
		{"/repo", "/elsewhere/main.go", "/elsewhere/main.go"},
		{"/repo", "/repo", ""},
		{`C:\repo`, `C:\repo\sub\file.go`, "sub/file.go"},
		{`C:\repo`, `C:/repo/sub/file.go`, "sub/file.go"},
		{`C:\repo`, "tracked.txt", "tracked.txt"},
		{`C:\repo`, `C:\repo`, ""},
		{"", "a/b/c.go", "a/b/c.go"},
	}
	for _, tc := range cases {
		if got := workspaceRelativePath(tc.root, tc.in); got != tc.want {
			t.Errorf("workspaceRelativePath(%q, %q) = %q, want %q", tc.root, tc.in, got, tc.want)
		}
	}
}

// Clicking a Read summary's filename in the live transcript must open a right
// side pane tab whose body comes from the workspace file API (the whole file,
// not the Read tool's snippet), keep the tool row's own fold untouched, reuse
// that tab for the same file (absolute or relative spelling), refresh on
// demand, and drop its fetch state when closed while remaining restorable.
func TestTranscriptFileClickOpensReusesAndClosesWorkspaceFileTab(t *testing.T) {
	h := newDesktopHarnessWith(t, wireCardSync())
	tt := h.tt

	fullText := "package main\n" + strings.Repeat("// filler line so the file is much longer than the snippet\n", 40) +
		"FULL_FILE_TAIL_SENTINEL\n"
	fullText2 := "package main\n// refreshed\nREFRESHED_TAIL_SENTINEL\n"
	var mu sync.Mutex
	currentBody := fileContentBody(t, fullText)
	contentCalls := 0
	h.fake.setRouteFunc("GET", "/api/v1/workspaces/"+wireWorkspace+"/files/content",
		func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			body := currentBody
			mu.Unlock()
			if r.URL.Query().Get("path") != "tracked.txt" {
				// An unnormalized path misses the fixture and would leave the
				// preview empty, failing the sentinel assertion below.
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"path":"missed","size":0,"text":""}`))
				return
			}
			mu.Lock()
			contentCalls++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		})

	// Expand the folded work history and its group so the Read summary row
	// (and its chip) is mounted in the transcript list.
	for i := 0; i < 3; i++ {
		tt.Frame()
	}
	for k, p := range h.d.transcript.open {
		if strings.HasPrefix(k, "history:") || strings.HasPrefix(k, "workgroup:") {
			*p = true
		}
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleButton, "Open tracked.txt")
		return ok
	}, "the Read filename chip to mount in the transcript")

	chip, _ := tt.AccessByRole(ui.RoleButton, "Open tracked.txt")
	tt.ClickAt(chip.Bounds.X+chip.Bounds.W/2, chip.Bounds.Y+chip.Bounds.H/2)

	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return codeEditorVisible(tt, "tracked.txt") && workspaceTabTextIs(h.d, "tracked.txt", fullText)
	}, "the side pane tab to mount the code editor and load the whole workspace file")

	tabKind := clientui.WorkspaceFileTabKind("tracked.txt")
	h.d.mu.Lock()
	paneTabs := append([]string(nil), h.d.paneTabs...)
	paneActive := h.d.paneActive
	paneOpen := h.d.paneOpen
	tab := h.d.paneFiles[workspaceFileStateKey(h.d.paneWorkspace, "tracked.txt")]
	h.d.mu.Unlock()
	if !paneOpen || countSidepaneTabs(paneTabs, tabKind) != 1 || paneActive < 0 || paneActive >= len(paneTabs) || paneTabs[paneActive] != tabKind {
		t.Fatalf("pane tabs = %v active=%d open=%v, want single active file tab", paneTabs, paneActive, paneOpen)
	}
	if tab == nil || !tab.loaded || tab.errText != "" || tab.text != fullText {
		t.Fatalf("tab fetch state = %+v, want complete file text", tab)
	}
	for k, p := range h.d.transcript.open {
		if strings.HasPrefix(k, "tool:") && *p {
			t.Errorf("clicking the filename unfolded tool disclosure %q", k)
		}
	}

	// Switch away and reopen via an absolute in-workspace path: dedup to the
	// same tab and do not refetch an already loaded file.
	h.d.openPaneWith(paneTabFiles)
	tt.Frame()
	mu.Lock()
	callsBeforeReopen := contentCalls
	mu.Unlock()
	h.d.openTranscriptFilePreview("/repo/tracked.txt")
	tt.Frame()
	h.d.mu.Lock()
	paneTabs = append([]string(nil), h.d.paneTabs...)
	paneActive = h.d.paneActive
	paneFileCount := len(h.d.paneFiles)
	h.d.mu.Unlock()
	if countSidepaneTabs(paneTabs, tabKind) != 1 || paneActive < 0 || paneActive >= len(paneTabs) || paneTabs[paneActive] != tabKind {
		t.Fatalf("after absolute-path reopen pane tabs = %v active=%d", paneTabs, paneActive)
	}
	if paneFileCount != 1 {
		t.Fatalf("paneFiles map entries = %d, want 1", paneFileCount)
	}
	mu.Lock()
	refetched := contentCalls != callsBeforeReopen
	refetchCalls := contentCalls
	mu.Unlock()
	if refetched {
		t.Fatalf("reopening an already loaded file refetched it: calls %d -> %d", callsBeforeReopen, refetchCalls)
	}

	// The header's refresh action replaces the body with the latest file text.
	mu.Lock()
	currentBody = fileContentBody(t, fullText2)
	mu.Unlock()
	if err := tt.Click("Refresh file"); err != nil {
		t.Fatalf("click refresh file: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return codeEditorVisible(tt, "tracked.txt") && workspaceTabTextIs(h.d, "tracked.txt", fullText2)
	}, "refresh to load the updated file text into the code editor")

	// Closing drops the cached fetch state and remembers the closed tab with
	// its file icon and leaf title; reopening reconstructs and refetches it.
	idx := -1
	for i, k := range h.d.paneTabs {
		if k == tabKind {
			idx = i
			break
		}
	}
	h.d.closePaneTab(idx)
	tt.Frame()
	h.d.mu.Lock()
	remaining := len(h.d.paneFiles)
	recentFound := false
	for _, entry := range h.d.recentClosedPaneTabs[h.d.paneWorkspace] {
		if entry.kind == tabKind {
			recentFound = true
		}
	}
	h.d.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("closing the file tab left %d cached states, want 0", remaining)
	}
	if !recentFound {
		t.Fatalf("closed file tab %q was not remembered in recent tabs", tabKind)
	}

	h.d.openPaneWith(tabKind)
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return codeEditorVisible(tt, "tracked.txt") && workspaceTabTextIs(h.d, "tracked.txt", fullText2)
	}, "reopening a closed file tab to reconstruct its state and refetch")
}

// TestPathInsideRootDirNormalizesCrossOSPaths proves root containment compares
// slash-normalized paths independent of the client's native separator, so a
// Windows client resolves a POSIX server's "/repo/..." paths against "/repo".
func TestPathInsideRootDirNormalizesCrossOSPaths(t *testing.T) {
	t.Parallel()
	cases := []struct {
		root, target, wantRel string
		wantOK                bool
	}{
		{"/repo", "/repo/tracked.txt", "tracked.txt", true},
		{"/repo/", "/repo/sub/a.txt", "sub/a.txt", true},
		{`C:\repo`, `C:\repo\src\main.go`, "src/main.go", true},
		{`C:\repo`, "C:/repo/src/main.go", "src/main.go", true},
		{`c:\repo`, "C:/REPO/UPPER.TXT", "UPPER.TXT", true},
		{"/repo", "C:/other/a.txt", "", false},
	}
	for _, tc := range cases {
		rel, ok := pathInsideRootDir(tc.root, tc.target)
		if rel != tc.wantRel || ok != tc.wantOK {
			t.Errorf("pathInsideRootDir(%q, %q) = (%q, %v), want (%q, %v)", tc.root, tc.target, rel, ok, tc.wantRel, tc.wantOK)
		}
	}
}
