//go:build e2e

package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Mobile multi-directory project e2e: drives the phone-sized macOS window of
// the mobile shell against a standalone artemisd over pairing links.

func findMobileWorkspace(t *testing.T, api *daemonAPI, id string) mdWorkspaceItem {
	t.Helper()
	for _, ws := range listMDWorkspaces(t, api) {
		if ws.ID == id {
			return ws
		}
	}
	t.Fatalf("workspace %s not found on server", id)
	return mdWorkspaceItem{}
}

// TestMobileMultiRootEditSwitchPrimaryAndNewDraftSession proves the mobile
// Edit project sheet adds a root and switches primary only on Save, never
// migrates an existing session's directory, and the action sheet's New
// session prepares a draft whose session lands in the new primary root.
func TestMobileMultiRootEditSwitchPrimaryAndNewDraftSession(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub:           []stubTurn{{Text: []string{"mobile switched primary reply"}}},
		workspaceFiles: map[string]string{"README.md": "# mobile main\n"},
		stubTitle:      "mobile switched primary",
	})
	rootA := evalSymlinks(t, mf.primary.workspace.Root)
	wsID := mf.primary.workspace.ID
	sid := mf.primary.api.createSession(wsID, "Before Root Switch")

	dirB := evalSymlinks(t, mustMkdirMD(t, mf.primary.home+"/mobile-side-beta"))

	mf.openMenuLabel("Workspace " + mf.primary.workspace.Name)
	mf.chooseAction("Edit project")
	mf.waitTree(10*time.Second, "edit project sheet form", func(s *treeSnapshot) bool {
		return s.byKey("mobile-project-editor-sheet-name") != nil &&
			s.byKey("mobile-project-editor-sheet-primary-badge-0") != nil
	})

	// Add folder B into draft, switch primary to B; nothing persisted yet.
	mf.press("mobile-project-editor-sheet-add-folder")
	mf.waitTree(10*time.Second, "sheet embedded browser", func(s *treeSnapshot) bool {
		return s.byKey("mobile-ws-sheet-browse-choose") != nil && s.byKey("mobile-dir-pick-"+dirB) != nil
	})
	pickMobileFolder(mf, "mobile-dir-pick-"+dirB, dirB)
	mf.press("mobile-ws-sheet-browse-choose")
	mf.waitTree(10*time.Second, "two roots in draft", func(s *treeSnapshot) bool {
		return s.byKey("mobile-project-editor-sheet-set-primary-1") != nil
	})
	mf.press("mobile-project-editor-sheet-set-primary-1")
	mf.waitTree(5*time.Second, "primary badge on B in draft", func(s *treeSnapshot) bool {
		return s.byKey("mobile-project-editor-sheet-primary-badge-1") != nil
	})
	if got := findMobileWorkspace(t, mf.primary.api, wsID).Root; got != rootA {
		t.Fatalf("mobile draft edit persisted primary before Save: %q want %q", got, rootA)
	}

	mf.press("mobile-ws-sheet-save")
	mf.waitTree(15*time.Second, "edit sheet unmounted and server primary is B", func(s *treeSnapshot) bool {
		ws := findMobileWorkspace(t, mf.primary.api, wsID)
		return s.byKey("mobile-workspace-body") == nil && s.byRole("dialog", "Edit project") == nil &&
			ws.Root == dirB && len(ws.Roots) == 2
	})
	if got := getMDSessionDir(t, mf.primary.api, sid); got != rootA {
		t.Errorf("existing mobile session cwd moved after primary switch: got %q want %q", got, rootA)
	}

	// New session from the project action sheet goes through async prepare.
	mf.goSessionsRoot()
	fresh := findMobileWorkspace(t, mf.primary.api, wsID)
	mf.waitTree(10*time.Second, "project row on root list", func(s *treeSnapshot) bool {
		return s.byLabel("Workspace "+fresh.Name) != nil
	})
	mf.openMenuLabel("Workspace " + fresh.Name)
	mf.waitTree(5*time.Second, "New session action enabled", func(s *treeSnapshot) bool {
		n := actionRowButton(s, "New session in "+fresh.Name)
		return n != nil && !n.Disabled()
	})
	mf.chooseAction("New session in " + fresh.Name)
	mf.waitTree(15*time.Second, "prepared draft page opens", func(s *treeSnapshot) bool {
		return s.byKey("draft-back") != nil
	})
	mf.sendPrompt("hello from new primary")

	mf.waitTree(30*time.Second, "reply rendered on new session page", func(s *treeSnapshot) bool {
		return s.hasText("mobile switched primary reply")
	})
	gotID, _ := findSessionInDir(t, mf.primary.api, dirB)
	if gotID == "" {
		t.Fatalf("no session directory under new primary %s after prompt", dirB)
	}
	if gotID == sid {
		t.Errorf("new session reused pre-existing session id %s", sid)
	}
	if got := getMDSessionDir(t, mf.primary.api, sid); got != rootA {
		t.Errorf("original session cwd changed after new session send: %q", got)
	}
	_ = rootA
}

// TestMobileComposerFileMentionAdditionalRoot proves mobile @file mention
// finds a file in a project's non-primary root and sends its markdown link.
func TestMobileComposerFileMentionAdditionalRoot(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub:           []stubTurn{{Text: []string{"mobile mention ok"}}},
		workspaceFiles: map[string]string{"README.md": "# mobile root a\n"},
		stubTitle:      "mobile mention",
	})
	wsID := mf.primary.workspace.ID
	rootA := evalSymlinks(t, mf.primary.workspace.Root)
	rootB := evalSymlinks(t, mustMkdirMD(t, mf.primary.home+"/mobile-mention-beta"))
	mentionFile := filepath.Join(rootB, "mobile-cross-note.md")
	if err := os.WriteFile(mentionFile, []byte("cross root note\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addMDRoot(t, mf.primary.api, wsID, []string{rootA, rootB}, rootA)
	ws := findMobileWorkspace(t, mf.primary.api, wsID)

	mf.goSessionsRoot()
	mf.openWorkspaceByName(ws.Name)
	mf.openNewDraft()
	mf.typeComposer("@mobile-cross-note")

	row := mf.waitTree(15*time.Second, "mobile mention row from root B", func(s *treeSnapshot) bool {
		return s.byKey("file-mention-row-"+mentionFile) != nil
	}).byKey("file-mention-row-" + mentionFile)
	mf.tapNode(row)
	mf.waitTree(5*time.Second, "mobile mention chosen and panel rows gone", func(s *treeSnapshot) bool {
		return s.byKey("file-mention-row-"+mentionFile) == nil
	})
	mf.press("primary-send")

	mf.waitTree(30*time.Second, "mobile mention reply rendered", func(s *treeSnapshot) bool {
		return s.hasText("mobile mention ok")
	})
	wantLink := "[mobile-cross-note.md](" + mentionFile + ")"
	joined := strings.Join(mf.stub.userTexts(), "\n")
	if !strings.Contains(joined, wantLink) {
		t.Errorf("mobile prompt missing canonical file link %q: %q", wantLink, joined)
	}
}

// TestMobileSettingsSkillsRootSelectorAndRefresh proves mobile's root
// SettingsSelectTouch switches the Skills page between project roots and
// skills-refresh reloads the selected additional root.
func TestMobileSettingsSkillsRootSelectorAndRefresh(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{"README.md": "# mobile skills root a\n"},
	})
	wsID := mf.primary.workspace.ID
	rootA := evalSymlinks(t, mf.primary.workspace.Root)
	rootB := evalSymlinks(t, mustMkdirMD(t, mf.primary.home+"/mobile-skills-beta"))
	writeMDSkill(t, rootA, "alpha-mobile-skill", "Alpha mobile skill")
	writeMDSkill(t, rootB, "beta-mobile-skill", "Beta mobile skill")
	addMDRoot(t, mf.primary.api, wsID, []string{rootA, rootB}, rootA)
	ws := findMobileWorkspace(t, mf.primary.api, wsID)
	baseA, baseB := filepath.Base(rootA), filepath.Base(rootB)

	mf.openSettingsCategory("skills")
	mf.waitTree(10*time.Second, "mobile skills page", func(s *treeSnapshot) bool {
		return s.byKey("skill-scope") != nil
	})
	mf.press("skill-scope")
	mf.waitTree(5*time.Second, "project scope menu item", func(s *treeSnapshot) bool {
		return menuItemByLabel(s, ws.Name) != nil
	})
	mf.tapNode(menuItemByLabel(mf.client.tree(mf.winID), ws.Name))
	mf.waitTree(15*time.Second, "root A skill listed with root selector", func(s *treeSnapshot) bool {
		return s.hasText("alpha-mobile-skill") && s.byLabel("Folder: "+baseA) != nil
	})
	if s := mf.client.tree(mf.winID); s.hasText("beta-mobile-skill") {
		t.Errorf("mobile root A view listed root B skill: %s", s.summarize(80))
	}

	// Open the root selector and tap root B's menu row.
	pressAndWaitM(mf, "root B option in selector popup", 10*time.Second, func(s *treeSnapshot) bool {
		return menuItemByLabel(s, baseB) != nil
	}, func() {
		if tr := mf.client.tree(mf.winID).byLabel("Folder: " + baseA); tr != nil {
			mf.tapNode(tr)
		}
	})
	mf.tapNode(menuItemByLabel(mf.client.tree(mf.winID), baseB))
	mf.waitTree(15*time.Second, "root B skill listed after selector switch", func(s *treeSnapshot) bool {
		return s.hasText("beta-mobile-skill") && !s.hasText("alpha-mobile-skill")
	})

	// skills-refresh must reset root B's fetch gate, not root A's.
	writeMDSkill(t, rootB, "beta-fresh-mobile", "Added while B selected on mobile")
	pressAndWaitM(mf, "skills-refresh loads the new skill in root B", 15*time.Second, func(s *treeSnapshot) bool {
		return s.hasText("beta-fresh-mobile")
	}, func() {
		if btn := mf.client.tree(mf.winID).byKey("skills-refresh"); btn != nil {
			mf.pressNode(btn)
		}
	})
}
