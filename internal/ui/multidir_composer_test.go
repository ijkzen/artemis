package ui

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// TestComposerFileMentionInsertPreservesTextAndUsesTargetPath protects the
// @file panel's insertion contract: only the `@query` trigger at the caret is
// replaced, surrounding prompt text stays intact, cwd-root files use relative
// mention targets and other roots use absolute ones, and Esc keeps text.
func TestComposerFileMentionInsertPreservesTextAndUsesTargetPath(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	items := []clientui.FileMentionItem{
		{Name: "main.go", RelativePath: "src/main.go", RootName: "cwd-a", MentionPath: "src/main.go", AbsPath: "/cwd-a/src/main.go"},
		{Name: "server.go", RelativePath: "cmd/server.go", RootName: "side-b", MentionPath: "/side-b/cmd/server.go", AbsPath: "/side-b/cmd/server.go"},
	}
	var queried []string
	h.c.actions.Files = func() []clientui.FileMentionItem { return items }
	h.c.actions.SearchFiles = func(q string) { queried = append(queried, q) }

	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	h.c.setPrompt("before @gui after")
	// Put caret right after "@gui" (between "gui" and " after").
	caret := len([]rune("before @gui"))
	h.c.doc.SetSelection(caret, caret)
	tt.Frame()

	if !h.c.fileMentionActive() {
		t.Fatal("@file panel is not active for a mid-text @ trigger")
	}
	if len(queried) == 0 || queried[len(queried)-1] != "gui" {
		t.Fatalf("SearchFiles queries = %v, want last query 'gui'", queried)
	}
	// Both root badges show on their candidate rows.
	if !tt.HasText("cwd-a") || !tt.HasText("side-b") {
		t.Fatalf("root badges missing in file mention panel: %q", tt.Texts())
	}
	// Click second row by its unique accessible name (AbsPath).
	rowInfo, ok := tt.AccessByRole(ui.RoleButton, "/side-b/cmd/server.go")
	if !ok {
		t.Fatalf("second file row button not accessible by AbsPath: %q", tt.Texts())
	}
	tt.ClickAt(rowInfo.Bounds.X+rowInfo.Bounds.W/2, rowInfo.Bounds.Y+rowInfo.Bounds.H/2)
	tt.Frame()
	if got := h.c.prompt(); got != "before [server.go](/side-b/cmd/server.go)  after" {
		t.Fatalf("canonical prompt after picking row 2 = %q", got)
	}

	// Fresh relative mention for cwd-root file produces ./src/main.go link.
	h.c.setPrompt("@a")
	h.c.doc.SetSelection(2, 2)
	tt.Frame()
	h.c.chooseFile(items[0])
	if got := h.c.prompt(); got != "[main.go](./src/main.go) " {
		t.Errorf("cwd root file mention = %q, want [main.go](./src/main.go) ", got)
	}

	// Escape dismisses the panel without changing prompt text.
	h.c.setPrompt("@esc")
	h.c.doc.SetSelection(4, 4)
	h.c.fileState.dismissed = false
	tt.Frame()
	if !h.c.fileMentionActive() {
		t.Fatal("expected file panel active before Esc")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if h.c.fileMentionActive() || h.c.prompt() != "@esc" {
		t.Errorf("Esc did not dismiss file panel cleanly: active=%v prompt=%q", h.c.fileMentionActive(), h.c.prompt())
	}
}

// TestDesktopFileSearchMergesRootsWithCwdRelativeAndOtherAbsolute protects
// shell multi-root search merging: roots = [cwd, other project roots], cwd
// items use relative mentionPath, other roots use absolute path, duplicates
// by absolute path are removed keeping first (cwd), and query is forwarded.
func TestDesktopFileSearchMergesRootsWithCwdRelativeAndOtherAbsolute(t *testing.T) {
	h := newDesktopHarness(t)
	wsJSON := `{"id":"` + wireWorkspace + `","root":"/cwd-a","roots":[{"root":"/cwd-a","isPrimary":true},{"root":"/side-b","isPrimary":false}],` +
		`"name":"repo","revision":1,"created":5}`
	h.fake.setRouteFunc("GET", "/api/v1/workspaces", func(w http.ResponseWriter, _ *http.Request) {
		writeRawJSON(w, http.StatusOK, `{"items":[`+wsJSON+`]}`)
	})
	var mu sync.Mutex
	var gotQueries []string
	h.fake.setRouteFunc("GET", "/api/v1/workspaces/"+wireWorkspace+"/files/search", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		root := r.URL.Query().Get("root")
		mu.Lock()
		gotQueries = append(gotQueries, root+"|"+q)
		mu.Unlock()
		switch root {
		case "/cwd-a":
			writeRawJSON(w, http.StatusOK, `{"items":[`+
				`{"name":"only-a.txt","path":"/cwd-a/only-a.txt","relativePath":"only-a.txt","type":"file"},`+
				`{"name":"dup.txt","path":"/cwd-a/dup.txt","relativePath":"dup.txt","type":"file"}]}`)
		case "/side-b":
			writeRawJSON(w, http.StatusOK, `{"items":[`+
				`{"name":"only-b.txt","path":"/side-b/sub/only-b.txt","relativePath":"sub/only-b.txt","type":"file"},`+
				`{"name":"dup.txt","path":"/cwd-a/dup.txt","relativePath":"other/dup.txt","type":"file"}]}`)
		default:
			writeRawJSON(w, http.StatusOK, `{"items":[]}`)
		}
	})

	server, _, ok := h.d.activeServer()
	if !ok {
		t.Fatal("no active server in harness")
	}
	if err := server.RefreshLists(context.Background()); err != nil {
		t.Fatalf("RefreshLists: %v", err)
	}
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		ws := server.Workspaces()
		return len(ws) == 1 && len(ws[0].Roots) == 2
	}, "the two-root workspace projection")

	h.d.draftWorkspace = wireWorkspace
	h.d.mu.Lock()
	h.d.activeSessionID = ""
	h.d.mu.Unlock()

	_, cwd, _, roots := h.d.composerFileScope()
	if cwd != "/cwd-a" || len(roots) != 2 || roots[0] != "/cwd-a" || roots[1] != "/side-b" {
		t.Fatalf("composerFileScope roots = %v (cwd %q), want [/cwd-a /side-b]", roots, cwd)
	}

	h.d.searchComposerFiles("needle")
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		return !h.d.composerFilesLoading() && h.d.composerFiles() != nil
	}, "the cross-root file search to land")

	merged := h.d.composerFiles()
	if len(merged) != 3 {
		t.Fatalf("merged items = %+v, want 3 deduplicated items", merged)
	}
	byAbs := map[string]clientui.FileMentionItem{}
	for _, item := range merged {
		byAbs[item.AbsPath] = item
	}
	if item, ok := byAbs["/cwd-a/only-a.txt"]; !ok || item.MentionPath != "only-a.txt" {
		t.Errorf("cwd item = %+v, want relative mention path 'only-a.txt'", item)
	}
	if item, ok := byAbs["/side-b/sub/only-b.txt"]; !ok || item.MentionPath != "/side-b/sub/only-b.txt" || item.RootName != "side-b" {
		t.Errorf("side root item = %+v, want absolute mention path and side-b root name", item)
	}
	if item := byAbs["/cwd-a/dup.txt"]; item.MentionPath != "dup.txt" {
		t.Errorf("duplicate file kept wrong root's mention path: %+v, want cwd's 'dup.txt'", item)
	}
	mu.Lock()
	defer mu.Unlock()
	wantRequests := map[string]bool{"/cwd-a|needle": false, "/side-b|needle": false}
	for _, q := range gotQueries {
		if _, ok := wantRequests[q]; ok {
			wantRequests[q] = true
		}
	}
	for k, seen := range wantRequests {
		if !seen {
			t.Errorf("expected search request %q not seen in %v", k, gotQueries)
		}
	}
}

// TestPrepareProjectDraftFailureKeepsDraftAndQueuesPrimaryToast protects the
// primary-root gate on new-task draft entry: a 409 primary_root_missing never
// navigates away from the open draft and surfaces the short localized toast.
func TestPrepareProjectDraftFailureKeepsDraftAndQueuesPrimaryToast(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("POST", "/api/v1/workspaces/ws_missing/prepare-session", 409,
		`{"error":{"type":"conflict","code":"primary_root_missing","message":"missing","status":409}}`)
	server, _, _ := h.d.activeServer()
	origWorkspace := string(server.Workspaces()[0].ID)
	h.d.startDraft(origWorkspace)
	h.tt.Frame()
	if h.d.draftWorkspace != origWorkspace {
		t.Fatalf("draft did not open initially: %q", h.d.draftWorkspace)
	}

	h.d.prepareProjectDraft("ws_missing")
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		return h.tt.HasText("The project's primary folder was deleted or moved")
	}, "the missing-primary toast rendered on screen")
	h.d.mu.Lock()
	draftWS := h.d.draftWorkspace
	h.d.mu.Unlock()
	if draftWS != origWorkspace {
		t.Errorf("failed prepare switched draft to %q, want unchanged %q", draftWS, origWorkspace)
	}
}

// TestPrimaryMissingDisablesProjectNewSessionButton protects sidebar gating:
// a project whose primary root is missing dims/disables new-session actions
// with the exact reason while its row remains expandable.
func TestPrimaryMissingDisablesProjectNewSessionButton(t *testing.T) {
	h := newDesktopHarness(t)
	wsJSON := `{"id":"` + wireWorkspace + `","root":"/gone","roots":[{"root":"/gone","isPrimary":true}],` +
		`"primaryRootStatus":"missing","name":"repo","revision":2,"created":5}`
	h.fake.setRouteFunc("GET", "/api/v1/workspaces", func(w http.ResponseWriter, _ *http.Request) {
		writeRawJSON(w, http.StatusOK, `{"items":[`+wsJSON+`]}`)
	})
	server, _, _ := h.d.activeServer()
	if err := server.RefreshLists(context.Background()); err != nil {
		t.Fatal(err)
	}
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		ws := server.Workspaces()
		return len(ws) == 1 && ws[0].PrimaryRootStatus.Or("available") == "missing"
	}, "the missing primaryRootStatus projection")
	tt := h.tt
	row, ok := tt.Find("repo")
	if !ok {
		t.Fatalf("project row text not found: %q", tt.Texts())
	}
	tt.Move(row.X+row.W/2, row.Y+row.H/2)
	h.tt.Frame()
	info, ok := tt.AccessByRole(ui.RoleButton, "The project's primary folder was deleted or moved")
	if !ok || !info.Disabled {
		t.Fatalf("ws-new missing/disabled mismatch: ok=%v disabled=%v texts=%q", ok, info.Disabled, tt.Texts())
	}
}
