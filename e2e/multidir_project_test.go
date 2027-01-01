//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Multi-directory project e2e: real macOS desktop window, real artemisd,
// scripted model turns over HTTP. Covers roots membership, primary switching,
// per-session cwd stability, additional-root trust contrast, @file cross-root
// mentions, root file menus, missing-primary gating, and per-root settings.

func (s *stubServer) replaceScript(turns ...stubTurn) {
	s.mu.Lock()
	s.turns = turns
	s.usedScript = map[int]bool{}
	s.startedScript = map[int]bool{}
	s.next = 0
	s.served = 0
	s.mu.Unlock()
}

func mustMkdirMD(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

type mdWorkspaceItem struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Root              string `json:"root"`
	Revision          int64  `json:"revision"`
	NameOverridden    bool   `json:"nameOverridden"`
	PrimaryRootStatus string `json:"primaryRootStatus"`
	Roots             []struct {
		Root      string `json:"root"`
		IsPrimary bool   `json:"isPrimary"`
	} `json:"roots"`
}

func listMDWorkspaces(t *testing.T, api *daemonAPI) []mdWorkspaceItem {
	t.Helper()
	var out struct {
		Items []mdWorkspaceItem `json:"items"`
	}
	if err := api.do("GET", "/api/v1/workspaces", nil, &out); err != nil {
		t.Fatalf("GET /workspaces: %v", err)
	}
	return out.Items
}

func createMDWorkspace(t *testing.T, api *daemonAPI, roots []string, primary string) mdWorkspaceItem {
	t.Helper()
	body := map[string]any{"roots": roots}
	if primary != "" {
		body["primaryRoot"] = primary
	}
	var ws mdWorkspaceItem
	if err := api.do("POST", "/api/v1/workspaces", body, &ws); err != nil {
		t.Fatalf("POST /workspaces (roots=%v): %v", roots, err)
	}
	return ws
}

func getMDSessionDir(t *testing.T, api *daemonAPI, sessionID string) string {
	t.Helper()
	var out struct {
		Directory string `json:"directory"`
	}
	if err := api.do("GET", "/api/v1/sessions/"+sessionID, nil, &out); err != nil {
		t.Fatalf("GET /sessions/%s: %v", sessionID, err)
	}
	return out.Directory
}

func addMDRoot(t *testing.T, api *daemonAPI, wsID string, roots []string, primary string) mdWorkspaceItem {
	t.Helper()
	var cur mdWorkspaceItem
	if err := api.do("GET", "/api/v1/workspaces/"+wsID, nil, &cur); err != nil {
		t.Fatalf("GET /workspaces/%s: %v", wsID, err)
	}
	body := map[string]any{"baseRevision": cur.Revision, "roots": roots}
	if primary != "" {
		body["primaryRoot"] = primary
	}
	var ws mdWorkspaceItem
	if err := api.do("PATCH", "/api/v1/workspaces/"+wsID, body, &ws); err != nil {
		t.Fatalf("PATCH /workspaces/%s roots: %v", wsID, err)
	}
	return ws
}

func writeMDSkill(t *testing.T, root, name, desc string) {
	t.Helper()
	p := filepath.Join(root, ".artemis", "skills", name, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\nBody of %s.\n", name, desc, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func toolArgsJSON(t *testing.T, kv map[string]string) string {
	t.Helper()
	raw, err := json.Marshal(kv)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func stubSawToolOutput(f *appFixture, sub string) bool {
	for _, req := range f.stub.recorded() {
		for _, tt := range req.ToolTexts {
			if strings.Contains(tt, sub) {
				return true
			}
		}
	}
	return false
}

func stubSawContext(f *appFixture, sub string) bool {
	for _, req := range f.stub.recorded() {
		if strings.Contains(req.System, sub) {
			return true
		}
		for _, m := range req.Messages {
			if strings.Contains(string(m.Content), sub) {
				return true
			}
		}
	}
	return false
}

func openProjectContextItem(f *appFixture, projectName, itemLabel string) {
	f.t.Helper()
	row := f.waitTree(15*time.Second, "project row "+projectName, func(s *treeSnapshot) bool {
		return s.byLabel("Project "+projectName) != nil
	}).byLabel("Project " + projectName)
	f.rightClick(row)
	f.chooseMenuItem(itemLabel)
}

// TestMultiDirDesktopEditorCreateSwitchPrimaryAndTrust proves that the create
// ProjectEditor collects roots and a primary choice locally (zero POST before
// Save), auto-names from roots[0] while creating sessions in primary root B,
// lists A in <env> Additional working directories, and lets the agent write
// inside additional root A without an external_directory approval.
func TestMultiDirDesktopEditorCreateSwitchPrimaryAndTrust(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{stub: []stubTurn{{Text: []string{"unused"}}}, stubTitle: "multi root session"})
	dirA := evalSymlinks(t, mustMkdirMD(t, f.home+"/alpha-main"))
	dirB := evalSymlinks(t, mustMkdirMD(t, f.home+"/beta-home"))
	f.stub.replaceScript(
		stubTurn{Tools: []stubTool{{Name: "write", Args: toolArgsJSON(t, map[string]string{
			"path": filepath.Join(dirA, "agent-in-alpha.txt"), "content": "alpha trust body 771\n",
		})}}},
		stubTurn{Text: []string{"wrote into alpha additional root"}},
	)

	header := f.client.tree(f.winID).byKey("projects-toggle")
	f.hover(header)
	f.pressNode(f.waitTree(5*time.Second, "add workspace button", func(s *treeSnapshot) bool { return s.byKey("add-workspace") != nil }).byKey("add-workspace"))
	f.waitTree(10*time.Second, "create editor modal", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-panel") != nil && s.byKey("project-editor-browse-empty") != nil
	})

	// Add root A through the embedded browser, then root B via Add folder.
	f.press("project-editor-browse-empty")
	f.waitTree(10*time.Second, "browser shows A", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-browse-open-"+dirA) != nil
	})
	f.pickProjectFolder("project-editor-browse", dirA)
	pressDesktopBrowseChoose(f)
	f.waitTree(10*time.Second, "A in draft as primary", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-primary-badge-0") != nil
	})

	f.press("project-editor-add-folder")
	f.waitTree(10*time.Second, "browser shows B", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-browse-open-"+dirB) != nil
	})
	f.pickProjectFolder("project-editor-browse", dirB)
	pressDesktopBrowseChoose(f)
	f.waitTree(10*time.Second, "both A and B in draft, A primary", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-set-primary-1") != nil && s.byKey("project-editor-primary-badge-0") != nil
	})

	// Switch primary to B in draft and Save.
	f.press("project-editor-set-primary-1")
	f.waitTree(5*time.Second, "B badge is primary in draft", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-primary-badge-1") != nil
	})
	if items := listMDWorkspaces(t, f.api); len(items) != 0 {
		t.Fatalf("draft edits wrote workspaces to server before Save: %+v", items)
	}
	f.press("project-editor-dialog-save")
	f.waitTree(20*time.Second, "modal closed and sidebar row named after roots[0] (A)", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-panel") == nil && s.byLabel("Project alpha-main") != nil
	})
	items := listMDWorkspaces(t, f.api)
	if len(items) != 1 || items[0].Root != dirB || items[0].Name != "alpha-main" || len(items[0].Roots) != 2 {
		t.Fatalf("created workspace = %+v, want primary dirB=%s and auto name alpha-main with 2 roots", items, dirB)
	}
	wsID := items[0].ID

	// Open draft via ws-new (primary B) and run a write into non-primary A.
	f.hover(f.client.tree(f.winID).byLabel("Project alpha-main"))
	f.pressNode(f.waitTree(5*time.Second, "ws-new for project", func(s *treeSnapshot) bool { return s.byKey("ws-new-"+wsID) != nil }).byKey("ws-new-" + wsID))
	f.waitTree(15*time.Second, "project draft composer after prepare", func(s *treeSnapshot) bool {
		return s.byRolePrefix("textField", composerInputPrefix) != nil
	})
	f.typeComposer("write a file into alpha")
	f.press("primary-send")

	f.waitTree(40*time.Second, "tool ran and reply streamed without approval dock", func(s *treeSnapshot) bool {
		return s.hasText("wrote into alpha additional root") && composerIdle(s)
	})
	if s := f.client.tree(f.winID); s.byKey("approval-options") != nil {
		t.Fatalf("external_directory approval dock appeared for additional root A: %s", s.summarize(80))
	}
	got, err := os.ReadFile(filepath.Join(dirA, "agent-in-alpha.txt"))
	if err != nil || string(got) != "alpha trust body 771\n" {
		t.Fatalf("additional root write on disk = %q, err=%v", got, err)
	}
	// Session cwd must be primary B, while <env> lists A as additional directory.
	var sessList struct {
		Items []struct {
			ID          string `json:"id"`
			WorkspaceID string `json:"workspaceID"`
			Directory   string `json:"directory"`
		} `json:"items"`
	}
	if err := f.api.do("GET", "/api/v1/sessions?limit=20", nil, &sessList); err != nil {
		t.Fatalf("GET /sessions: %v", err)
	}
	foundCWD := false
	for _, s := range sessList.Items {
		if s.WorkspaceID == wsID {
			if s.Directory != dirB {
				t.Errorf("new session directory = %q, want primary B %q", s.Directory, dirB)
			}
			foundCWD = true
		}
	}
	if !foundCWD {
		t.Fatalf("no session recorded for project %s in %+v", wsID, sessList.Items)
	}
	if !stubSawContext(f, "Additional working directories:") || !stubSawContext(f, dirA) {
		t.Errorf("model context did not carry Additional working directories with %s", dirA)
	}
}

// TestMultiDirDesktopEditRootsKeepSessionCwdAndRevokeTrust proves editing
// roots never migrates an existing session's cwd, roots edits never move cwd
// even when primary switches, removing a primary in draft falls back to the
// remaining root, and an existing session loses its external_directory-free
// access as soon as root B is removed from the project.
func TestMultiDirDesktopEditRootsKeepSessionCwdAndRevokeTrust(t *testing.T) {
	t.Parallel()

	const marker = "beta-note-body-marker-5521"
	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"unused"}}},
		workspaceFiles:    map[string]string{"README.md": "# main\n"},
		registerWorkspace: true,
		stubTitle:         "cwd stable",
	})
	rootA := evalSymlinks(t, f.workspace)
	rootB := evalSymlinks(t, mustMkdirMD(t, f.home+"/side-beta"))
	if err := os.WriteFile(filepath.Join(rootB, "note-b.txt"), []byte(marker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.stub.replaceScript(
		stubTurn{Tools: []stubTool{{Name: "read", Args: toolArgsJSON(t, map[string]string{"path": filepath.Join(rootB, "note-b.txt")})}}},
		stubTurn{Text: []string{"first side read ok"}},
		stubTurn{Tools: []stubTool{{Name: "read", Args: toolArgsJSON(t, map[string]string{"path": filepath.Join(rootB, "note-b.txt")})}}},
		stubTurn{Text: []string{"second side read ok"}},
	)

	sid := f.api.createSession(f.workspaceID, "Pre-existing Before Roots Edit")
	f.waitTree(10*time.Second, "seeded session row in sidebar", func(s *treeSnapshot) bool {
		return s.byLabelPrefix("Session Pre-existing Before Roots Edit") != nil
	})
	if got := getMDSessionDir(t, f.api, sid); got != rootA {
		t.Fatalf("seeded session cwd = %q, want %q", got, rootA)
	}

	// Edit project via context menu: add root B and switch primary to B.
	openProjectContextItem(f, "workspace", "Edit project")
	f.waitTree(10*time.Second, "edit project modal", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-panel") != nil && s.byKey("project-editor-add-folder") != nil
	})
	f.press("project-editor-add-folder")
	f.waitTree(10*time.Second, "browse B", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-browse-open-"+rootB) != nil
	})
	f.pickProjectFolder("project-editor-browse", rootB)
	pressDesktopBrowseChoose(f)
	f.waitTree(5*time.Second, "B appended after A in draft", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-set-primary-1") != nil
	})
	f.press("project-editor-set-primary-1")
	f.waitTree(5*time.Second, "B primary in draft", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-primary-badge-1") != nil
	})
	f.press("project-editor-dialog-save")
	f.waitTree(15*time.Second, "edit modal saved and closed", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-panel") == nil
	})
	f.waitTree(15*time.Second, "server primary switched to B", func(s *treeSnapshot) bool {
		ws := listMDWorkspaces(t, f.api)
		return len(ws) == 1 && ws[0].Root == rootB && len(ws[0].Roots) == 2
	})
	if got := getMDSessionDir(t, f.api, sid); got != rootA {
		t.Errorf("existing session cwd moved after primary switch: got %q want %q", got, rootA)
	}

	// Open the existing session via its inner row button and confirm its group
	// becomes checked (never type into an open draft by mistake).
	srow := f.waitTree(10*time.Second, "session row button", func(s *treeSnapshot) bool {
		return s.byKey("ses-row-"+sid) != nil
	}).byKey("ses-row-" + sid)
	f.pressNode(srow)
	f.waitTree(10*time.Second, "existing session selected", func(s *treeSnapshot) bool {
		g := s.byKey("ses-shell-" + sid)
		return g != nil && g.has("checked")
	})
	f.waitComposer()
	beforeComp := f.stub.completions()
	f.typeComposer("read from side root now")
	f.press("primary-send")
	f.waitTree(40*time.Second, "first side read completes without approval", func(s *treeSnapshot) bool {
		return s.hasText("first side read ok") && composerIdle(s)
	})
	if s := f.client.tree(f.winID); s.byKey("approval-options") != nil {
		t.Fatalf("unexpected approval dock while B is an additional root: %s", s.summarize(80))
	}
	if !stubSawToolOutput(f, marker) {
		t.Fatalf("agent did not receive file content from additional root B (completions before=%d)", beforeComp)
	}
	var afterFirst struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := f.api.do("GET", "/api/v1/sessions?limit=20", nil, &afterFirst); err != nil {
		t.Fatalf("list sessions after first read: %v", err)
	}
	if len(afterFirst.Items) != 1 {
		t.Fatalf("first prompt created an extra session instead of running in %s: count=%d", sid, len(afterFirst.Items))
	}

	// Edit again: switch primary to B in draft then remove B -> primary falls
	// back to A in draft; Save leaves only root A and session cwd still A.
	openProjectContextItem(f, "workspace", "Edit project")
	f.waitTree(10*time.Second, "reopened edit modal", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-remove-root-1") != nil
	})
	// Reopened editor starts from the server's saved primary (B): the primary
	// badge must already sit on index 1 without another SetPrimary click.
	f.waitTree(5*time.Second, "B primary badge persisted into edit draft", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-primary-badge-1") != nil
	})
	f.press("project-editor-remove-root-1")
	f.waitTree(5*time.Second, "removing primary B falls back to A in draft", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-primary-badge-0") != nil && s.byKey("project-editor-remove-root-1") == nil
	})
	f.press("project-editor-dialog-save")
	f.waitTree(15*time.Second, "roots reduced to [A] on server", func(s *treeSnapshot) bool {
		ws := listMDWorkspaces(t, f.api)
		return s.byKey("project-editor-panel") == nil && len(ws) == 1 && len(ws[0].Roots) == 1 && ws[0].Root == rootA
	})
	if got := getMDSessionDir(t, f.api, sid); got != rootA {
		t.Errorf("session cwd after removing B = %q, want %q", got, rootA)
	}

	// Contrast: the same read of the same B file in the same session now asks
	// external_directory (B is no longer a project root).
	f.typeComposer("read from removed side root")
	f.press("primary-send")
	f.waitTree(25*time.Second, "approval dock appears once B is removed", func(s *treeSnapshot) bool {
		return s.byKey("approval-options") != nil
	})
}

// TestMultiDirDesktopComposerAtFileMentionAndFilesMenu proves @file mention
// searches an additional root, inserts a canonical markdown link token whose
// target is the absolute path outside cwd, and the sidebar menu offers one
// View files item per root with root B's tree rendered.
func TestMultiDirDesktopComposerAtFileMentionAndFilesMenu(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:      []stubTurn{{Text: []string{"mention reply ok"}}},
		stubTitle: "mention session",
	})
	rootA := evalSymlinks(t, mustMkdirMD(t, f.home+"/mention-alpha"))
	rootB := evalSymlinks(t, mustMkdirMD(t, f.home+"/mention-beta"))
	mentionFile := filepath.Join(rootB, "side-root-marker.md")
	if err := os.WriteFile(mentionFile, []byte("# side marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ws := createMDWorkspace(t, f.api, []string{rootA, rootB}, rootA)
	f.waitProjectRow(ws.Name, 15*time.Second)

	// Context menu lists one View files item per root.
	row := f.waitTree(10*time.Second, "project row", func(s *treeSnapshot) bool { return s.byLabel("Project "+ws.Name) != nil }).byLabel("Project " + ws.Name)
	f.rightClick(row)
	f.waitTree(5*time.Second, "both root View files items", func(s *treeSnapshot) bool {
		return s.byRole("menuItem", "View files · "+rootA) != nil && s.byRole("menuItem", "View files · "+rootB) != nil
	})
	// Choose View files in root B from a fresh context menu.
	f.rightClick(row)
	f.chooseMenuItem("View files · " + rootB)
	f.waitTree(15*time.Second, "files panel shows root B's marker file", func(s *treeSnapshot) bool {
		return s.hasText("side-root-marker.md")
	})

	// Open a draft in this project and type @ query for root B's file.
	f.hover(f.client.tree(f.winID).byLabel("Project " + ws.Name))
	f.pressNode(f.waitTree(5*time.Second, "ws-new button", func(s *treeSnapshot) bool {
		return s.byKey("ws-new-"+ws.ID) != nil
	}).byKey("ws-new-" + ws.ID))
	f.waitComposer()
	f.typeComposer("@side-root-marker")

	mentionRow := f.waitTree(15*time.Second, "mention row from root B", func(s *treeSnapshot) bool {
		return s.byKey("file-mention-row-"+mentionFile) != nil
	}).byKey("file-mention-row-" + mentionFile)
	f.clickNode(mentionRow)
	f.waitTree(5*time.Second, "mention row chosen and panel closed", func(s *treeSnapshot) bool {
		return s.byKey("file-mention-row-"+mentionFile) == nil
	})

	f.press("primary-send")
	f.waitTree(30*time.Second, "mention prompt sent and reply rendered", func(s *treeSnapshot) bool {
		return s.hasText("mention reply ok") && composerIdle(s)
	})
	wantLink := "[side-root-marker.md](" + mentionFile + ")"
	found := false
	for _, u := range f.stub.userTexts() {
		if strings.Contains(u, wantLink) {
			found = true
		}
	}
	if !found {
		t.Errorf("model user text missing canonical file link %q: got %v", wantLink, f.stub.userTexts())
	}
}

// TestMultiDirDesktopMissingPrimaryBlocksNewDraft proves deleting a project's
// primary directory on disk blocks preparing a new draft with the specified
// toast, never recreates the directory, and keeps the project and its
// historical session intact.
func TestMultiDirDesktopMissingPrimaryBlocksNewDraft(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"should never run"}}},
		workspaceFiles:    map[string]string{"README.md": "# doomed\n"},
		registerWorkspace: true,
		stubTitle:         "missing root",
	})
	rootDir := evalSymlinks(t, f.workspace)
	wsID := f.workspaceID
	sid := f.api.createSession(wsID, "History Before Delete")
	f.waitTree(15*time.Second, "seeded session and project draft visible", func(s *treeSnapshot) bool {
		return s.byLabelPrefix("Session History Before Delete") != nil && s.byRolePrefix("textField", composerInputPrefix) != nil
	})

	// A second healthy project provides another draft to switch to later.
	otherRoot := evalSymlinks(t, mustMkdirMD(t, f.home+"/healthy-other"))
	otherWS := createMDWorkspace(t, f.api, []string{otherRoot}, otherRoot)
	f.waitProjectRow(otherWS.Name, 15*time.Second)

	// Gate 1: draft of the doomed project is ALREADY open (app startup draft):
	// deleting primary then sending fails CreateSession with 409 and shows the
	// toast while restoring the draft text.
	f.waitComposer()
	f.typeComposer("unsent words before root deletion")
	if err := os.RemoveAll(rootDir); err != nil {
		t.Fatal(err)
	}
	f.press("primary-send")
	f.waitTree(15*time.Second, "send failure toast and preserved draft text", func(s *treeSnapshot) bool {
		n := s.byRolePrefix("textField", composerInputPrefix)
		return s.hasText("The project's primary folder was deleted or moved") && n != nil &&
			strings.Contains(n.Value, "unsent words before root deletion")
	})
	if _, err := os.Stat(rootDir); !os.IsNotExist(err) {
		t.Errorf("server recreated missing primary directory: stat err=%v", err)
	}

	// Gate 2: switch to the healthy project's draft via its ws-new, then try
	// the broken project's ws-new: prepare-session returns 409, the draft
	// stays on the healthy project and no directory is recreated.
	f.hover(f.client.tree(f.winID).byLabel("Project " + otherWS.Name))
	f.pressNode(f.waitTree(5*time.Second, "other project ws-new", func(s *treeSnapshot) bool {
		return s.byKey("ws-new-"+otherWS.ID) != nil
	}).byKey("ws-new-" + otherWS.ID))
	f.waitTree(15*time.Second, "healthy project draft open", func(s *treeSnapshot) bool {
		return s.byLabel("Project: "+otherWS.Name) != nil && s.byRolePrefix("textField", composerInputPrefix) != nil
	})
	f.hover(f.client.tree(f.winID).byLabel("Project workspace"))
	f.pressNode(f.waitTree(5*time.Second, "broken project ws-new", func(s *treeSnapshot) bool {
		b := s.byKey("ws-new-" + wsID)
		return b != nil && !b.Disabled()
	}).byKey("ws-new-" + wsID))
	f.waitTree(15*time.Second, "prepare failure toast and draft stays on healthy project", func(s *treeSnapshot) bool {
		return s.hasText("The project's primary folder was deleted or moved") && s.byLabel("Project: "+otherWS.Name) != nil
	})
	if _, err := os.Stat(rootDir); !os.IsNotExist(err) {
		t.Errorf("prepare failure recreated missing primary directory: stat err=%v", err)
	}
	// Seeded session history survives and remains openable (directory untouched).
	srow := f.waitTree(5*time.Second, "history session row still listed", func(s *treeSnapshot) bool {
		return s.byKey("ses-row-"+sid) != nil
	}).byKey("ses-row-" + sid)
	f.pressNode(srow)
	f.waitTree(15*time.Second, "historical session page still viewable", func(s *treeSnapshot) bool {
		g := s.byKey("ses-shell-" + sid)
		return g != nil && g.has("checked") && s.byRolePrefix("textField", composerInputPrefix) != nil
	})
	if got := getMDSessionDir(t, f.api, sid); got != rootDir {
		t.Errorf("historical session directory = %q, want preserved %q", got, rootDir)
	}
}

// TestMultiDirDesktopSettingsSkillsRootSelectorAndRefresh proves the Skills
// settings page's root selector switches between roots, and its Refresh
// button refetches the selected additional root rather than resetting the
// primary root's fetch gate.
func TestMultiDirDesktopSettingsSkillsRootSelectorAndRefresh(t *testing.T) {
	t.Parallel()

	base := evalSymlinks(t, t.TempDir())
	var rootA string
	rootA = filepath.Join(base, "alpha-skills-root")
	rootB := filepath.Join(base, "beta-skills-root")
	if err := os.MkdirAll(rootA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rootB, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMDSkill(t, rootA, "alpha-only-skill", "Skill only in root A")
	writeMDSkill(t, rootB, "beta-only-skill", "Skill only in root B")

	f := startApp(t, startOptions{stub: []stubTurn{{Text: []string{"unused"}}}})
	ws := createMDWorkspace(t, f.api, []string{rootA, rootB}, rootA)
	f.waitProjectRow(ws.Name, 15*time.Second)

	openSettings(f)
	gotoSettingsPage(f, "skills", "skill-scope")
	f.press("skill-scope")
	f.waitTree(5*time.Second, "project scope menu item", func(s *treeSnapshot) bool {
		return menuItemByLabel(s, ws.Name) != nil
	})
	f.pressNode(menuItemByLabel(f.client.tree(f.winID), ws.Name))
	f.waitTree(15*time.Second, "root A project skill listed", func(s *treeSnapshot) bool {
		return s.hasText("alpha-only-skill") && s.byKey("skills-root-select") != nil
	})
	if s := f.client.tree(f.winID); s.hasText("beta-only-skill") {
		t.Errorf("root B skill listed while root A selected: %s", s.summarize(80))
	}

	// Switch root selector to root B.
	f.press("skills-root-select")
	f.waitTree(5*time.Second, "root B menu item", func(s *treeSnapshot) bool {
		return menuItemByLabel(s, "beta-skills-root") != nil
	})
	f.pressNode(menuItemByLabel(f.client.tree(f.winID), "beta-skills-root"))
	f.waitTree(15*time.Second, "root B project skill listed after switch", func(s *treeSnapshot) bool {
		return s.hasText("beta-only-skill") && !s.hasText("alpha-only-skill")
	})

	// Drop a new skill into root B on disk and press the page's Refresh button:
	// the displayed root's cache gate must reset and refetch from root B.
	writeMDSkill(t, rootB, "beta-fresh-skill", "Added while root B selected")
	f.press("skills-refresh")
	f.waitTree(15*time.Second, "Refresh fetches newly written skill in root B", func(s *treeSnapshot) bool {
		return s.hasText("beta-fresh-skill")
	})
}
