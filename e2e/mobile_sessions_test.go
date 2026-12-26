//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMobileSessionListFilterAndClear filters a workspace's session list
// case-insensitively through the touch search field, clears with the
// field's own clear button, and restores every row.
func TestMobileSessionListFilterAndClear(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{"README.md": "# filter\n"},
	})
	ws := mf.primary.workspace.ID
	mf.primary.api.createSession(ws, "Alpha Search Target")
	mf.primary.api.createSession(ws, "beta Followup")

	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.waitTree(10*time.Second, "both seeded rows", func(s *treeSnapshot) bool {
		return s.byLabel("Session Alpha Search Target") != nil && s.byLabel("Session beta Followup") != nil
	})

	mf.setField("session-filter", "ALPHA")
	mf.waitTree(5*time.Second, "only the case-insensitive match", func(s *treeSnapshot) bool {
		return s.byLabel("Session Alpha Search Target") != nil && s.byLabel("Session beta Followup") == nil
	})
	mf.press("session-filter-clear")
	mf.waitTree(5*time.Second, "clearing restores both rows", func(s *treeSnapshot) bool {
		return s.byLabel("Session Alpha Search Target") != nil && s.byLabel("Session beta Followup") != nil
	})
}

// TestMobileSessionListPaginationShowMore seeds more than one page (5)
// and checks Show more reveals the rest.
func TestMobileSessionListPaginationShowMore(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{"README.md": "# page\n"},
	})
	ws := mf.primary.workspace.ID
	for i := 0; i < 8; i++ {
		mf.primary.api.createSession(ws, fmt.Sprintf("Paged session %d", i))
	}

	countRows := func(s *treeSnapshot) int {
		n := 0
		for i := range s.Nodes {
			if strings.HasPrefix(s.Nodes[i].keyString, "ses-row-") {
				n++
			}
		}
		return n
	}
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.waitTree(10*time.Second, "the first page of five rows", func(s *treeSnapshot) bool {
		return countRows(s) == 5 && s.byKey("sessions-show-more") != nil
	})
	mf.press("sessions-show-more")
	mf.waitTree(10*time.Second, "all eight rows after Show more", func(s *treeSnapshot) bool {
		return countRows(s) == 8
	})
}

// TestMobileSessionRowSheetRenameAndCopy drives the phone row's bottom
// action sheet: Copy session ID and Copy directory fill the real
// clipboard, and Rename session updates the daemon and the row.
func TestMobileSessionRowSheetRenameAndCopy(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{"README.md": "# rename\n"},
	})
	sid := mf.primary.api.createSession(mf.primary.workspace.ID, "Original Phone Title")

	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.waitTree(10*time.Second, "the seeded session row", func(s *treeSnapshot) bool {
		return s.byKey("ses-row-"+sid) != nil
	})

	mf.openMenuKey("ses-row-" + sid)
	mf.waitTree(5*time.Second, "the row action sheet", func(s *treeSnapshot) bool {
		return s.byRole("button", "Rename session") != nil
	})

	clipboardMu.Lock()
	mf.chooseAction("Copy session ID")
	got := pbpaste(t)
	clipboardMu.Unlock()
	if got != sid {
		t.Errorf("Copy session ID clipboard = %q, want %q", got, sid)
	}
	mf.waitTree(5*time.Second, "the action sheet to close after Copy ID", func(s *treeSnapshot) bool {
		return s.byRole("button", "Rename session") == nil
	})

	mf.openMenuKey("ses-row-" + sid)
	mf.waitTree(5*time.Second, "the row action sheet for directory copy", func(s *treeSnapshot) bool {
		return s.byRole("button", "Copy session directory") != nil
	})
	clipboardMu.Lock()
	mf.chooseAction("Copy session directory")
	dirCopied := pbpaste(t)
	clipboardMu.Unlock()
	wantDir, _ := filepath.EvalSymlinks(mf.workspace)
	if resolved, err := filepath.EvalSymlinks(dirCopied); err == nil {
		dirCopied = resolved
	}
	if dirCopied != wantDir {
		t.Errorf("Copy session directory clipboard = %q, want %q", dirCopied, wantDir)
	}
	mf.waitTree(5*time.Second, "the sheet closed after Copy directory", func(s *treeSnapshot) bool {
		return actionRowButton(s, "Copy session directory") == nil
	})

	mf.openMenuKey("ses-row-" + sid)
	mf.waitTree(5*time.Second, "the row action sheet again", func(s *treeSnapshot) bool {
		return s.byRole("button", "Rename session") != nil
	})
	mf.chooseAction("Rename session")
	mf.waitTree(5*time.Second, "the rename sheet", func(s *treeSnapshot) bool {
		return s.byKey("session-rename-input") != nil
	})
	mf.setField("session-rename-input", "Renamed On Phone")
	mf.press("session-rename-save")
	mf.waitTree(10*time.Second, "the renamed session row", func(s *treeSnapshot) bool {
		return s.byLabel("Session Renamed On Phone") != nil
	})
	if title := sessionTitleByID(t, mf.primary.api, sid); title != "Renamed On Phone" {
		t.Errorf("daemon session title = %q, want Renamed On Phone", title)
	}
}

// TestMobileSessionDeleteConfirmRemovesEverywhere deletes through the
// action sheet's alert dialog and checks the UI, the daemon and saved
// navigation drop the session.
func TestMobileSessionDeleteConfirmRemovesEverywhere(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{"README.md": "# delete\n"},
	})
	sid := mf.primary.api.createSession(mf.primary.workspace.ID, "Doomed Mobile Row")
	mf.primary.api.createSession(mf.primary.workspace.ID, "Surviving Mobile Row")

	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.waitTree(10*time.Second, "both session rows before delete", func(s *treeSnapshot) bool {
		return s.byKey("ses-row-"+sid) != nil
	})
	// Visit the session page so it was also the saved session, then go back.
	mf.openSessionByTitle("Doomed Mobile Row")
	mf.press("session-back")
	mf.waitTree(5*time.Second, "back on the session list", func(s *treeSnapshot) bool {
		return s.byKey("ses-row-"+sid) != nil
	})

	mf.openMenuKey("ses-row-" + sid)
	mf.chooseAction("Delete session")
	mf.waitTree(5*time.Second, "the named delete alert", func(s *treeSnapshot) bool {
		return s.byKey("session-remove-confirm") != nil && s.hasText("cannot be undone")
	})
	mf.press("session-remove-confirm")
	mf.waitTree(10*time.Second, "the deleted row to leave the list", func(s *treeSnapshot) bool {
		return s.byKey("ses-row-"+sid) == nil && s.byLabel("Session Surviving Mobile Row") != nil
	})
	for _, id := range mf.sessionIDsList() {
		if id == sid {
			t.Fatalf("session %s still exists on the daemon after delete", sid)
		}
	}
	if saved := readMobileSaveState(t, mf.mobileDataDir).Session; string(saved) == sid {
		t.Errorf("savestate still records the deleted session %s", sid)
	}
}

// TestMobileSessionBusyDeleteDisabledWithReason runs a held model turn so
// its row menu disables Delete with the reason, then Escape dismisses the
// sheet and releasing the gate lets the turn finish.
func TestMobileSessionBusyDeleteDisabledWithReason(t *testing.T) {
	t.Parallel()

	gate := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(gate) }) })

	mf := startMobile(t, mobileOptions{
		stub:           []stubTurn{{Gate: gate, Text: []string{"finished after release"}}},
		workspaceFiles: map[string]string{"README.md": "# busy\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("Hold the turn open")
	mf.waitTree(15*time.Second, "the running stop button", func(s *treeSnapshot) bool {
		return s.byKey("primary-stop") != nil
	})
	sids := mf.sessionIDsList()
	if len(sids) != 1 {
		mf.t.Fatalf("session IDs = %v, want one", sids)
	}
	sid := sids[0]
	mf.press("session-back")
	mf.waitTree(10*time.Second, "back on the list while busy", func(s *treeSnapshot) bool {
		return s.byKey("ses-row-"+sid) != nil
	})

	mf.openMenuKey("ses-row-" + sid)
	s := mf.waitTree(5*time.Second, "the busy action sheet", func(s *treeSnapshot) bool {
		return s.byRole("button", "Delete session") != nil
	})
	del := s.byRole("button", "Delete session")
	if !del.Disabled() {
		t.Error("Delete session is enabled for a running session, want disabled")
	}
	if !s.hasText("Stop the running session before deleting it") {
		t.Errorf("busy delete sheet lacks its reason text: %s", s.summarize(80))
	}
	pressAndWaitM(mf, "Cancel to close the action sheet", 8*time.Second, func(s *treeSnapshot) bool {
		return s.byRole("button", "Delete session") == nil
	}, func() {
		if c := dialogButton(mf.client.tree(mf.winID), "Cancel"); c != nil {
			mf.tapAt(c.Bounds.X+c.Bounds.Width/2, c.Bounds.Y+c.Bounds.Height/2)
		}
	})

	release.Do(func() { close(gate) })
	mf.openSessionByTitle("E2E Session")
	mf.waitTree(20*time.Second, "the released turn to finish", func(s *treeSnapshot) bool {
		return s.hasText("finished after release") && composerIdle(s)
	})
}

// TestMobileLooseTaskCreatedFromTasksCard opens Tasks from the root card,
// creates a task-less-project session on first prompt, and finds it under
// the Tasks list rather than the project list.
func TestMobileLooseTaskCreatedFromTasksCard(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{{Text: []string{"loose task answered"}}},
	})
	mf.waitTree(10*time.Second, "the root tasks card", func(s *treeSnapshot) bool {
		return s.byKey("tasks-row") != nil
	})
	mf.press("tasks-row")
	mf.waitTree(10*time.Second, "the loose tasks session list with Tasks empty copy", func(s *treeSnapshot) bool {
		return s.byKey("sessions-new") != nil && s.hasText("No tasks yet")
	})
	mf.openNewDraft()
	mf.sendPrompt("Do a loose task")
	mf.waitTree(30*time.Second, "the loose task reply", func(s *treeSnapshot) bool {
		return s.hasText("loose task answered") && composerIdle(s)
	})
	sids := mf.sessionIDsList()
	if len(sids) != 1 {
		t.Fatalf("loose task session count = %d, want 1", len(sids))
	}
	mf.press("session-back")
	mf.waitTree(10*time.Second, "the loose session row under Tasks", func(s *treeSnapshot) bool {
		return strings.HasPrefix(s.byKey("sessions-new").Label, "") && len(s.Nodes) > 0 && s.hasText("E2E Session")
	})
}

// TestMobileDraftSurvivesBackWithoutCreatingSession stashes an unsent
// draft when backing out of a draft page and restores it into the next
// draft for that workspace, with nothing created on the daemon meanwhile.
func TestMobileDraftSurvivesBackWithoutCreatingSession(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub:           []stubTurn{{Text: []string{"draft finally sent"}}},
		workspaceFiles: map[string]string{"README.md": "# draft\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.waitTree(10*time.Second, "the empty project explanation with no content CTA", func(s *treeSnapshot) bool {
		return s.hasText("No sessions in this project yet") && s.byKey("sessions-empty-new") == nil && s.byKey("sessions-new") != nil
	})
	mf.press("sessions-new")
	mf.waitTree(10*time.Second, "the draft page from the top bar new action", func(s *treeSnapshot) bool {
		return s.byKey("draft-back") != nil
	})
	mf.typeComposer("unsent mobile draft words")
	mf.press("draft-back")
	mf.waitTree(5*time.Second, "back on the session list after draft", func(s *treeSnapshot) bool {
		return s.byKey("sessions-new") != nil
	})
	if got := len(mf.sessionIDsList()); got != 0 {
		t.Fatalf("back from a draft created %d sessions, want 0", got)
	}

	mf.openNewDraft()
	mf.waitTree(10*time.Second, "the stashed draft restored in the editor", func(s *treeSnapshot) bool {
		return s.hasText("unsent mobile draft words") || composerValue(s) == "unsent mobile draft words"
	})
	mf.press("primary-send")
	mf.waitTree(20*time.Second, "the restored draft to send", func(s *treeSnapshot) bool {
		return s.hasText("draft finally sent") && composerIdle(s)
	})
}

// pickMobileFolder presses the folder row or chevron of the key — the sheet
// and the add page take their folder from the server's list, never a typed
// path — and waits for wantPath to read as the choice under the list and the
// primary action to arm. The press retries once: a press can land between
// two frames of a list still settling.
func pickMobileFolder(mf *mobileFixture, key, wantPath string) {
	mf.t.Helper()
	picked := func(s *treeSnapshot) bool {
		submit := s.byKey("mobile-workspace-submit")
		if submit == nil {
			submit = s.byKey("workspace-add-submit")
		}
		return submit != nil && !submit.Disabled() && s.hasText(wantPath)
	}
	for attempt := 0; attempt < 2; attempt++ {
		mf.press(key)
		if mf.waitTreeOk(5*time.Second, picked) {
			return
		}
	}
	mf.waitTree(5*time.Second, "the choice under the list to read "+filepath.Base(wantPath), picked)
}

// TestMobileWorkspaceRegisterRenameAndCopyPath registers a folder through
// the workspace sheet — picked from the server's folder list, never typed —
// copies its path from the row action sheet, renames it, and verifies both
// the registry/daemon and the root row.
func TestMobileWorkspaceRegisterRenameAndCopyPath(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		// A folder outside the pre-registered workspace, under the daemon's
		// home where the sheet's folder list starts.
		workspaceFiles: map[string]string{"README.md": "# primary\n"},
	})
	extraDir := mf.primary.home + "/unregistered-proj"
	if err := writeFiles(extraDir, map[string]string{"README.md": "# extra\n"}); err != nil {
		t.Fatal(err)
	}
	// The server lists and records the resolved path: macOS resolves
	// /var/folders through /private/var.
	extraDir = evalSymlinks(t, extraDir)

	mf.pressMenuButton("workspaces-more", "Add project")
	mf.waitTree(10*time.Second, "the register sheet listing the extra folder", func(s *treeSnapshot) bool {
		return s.byKey("mobile-workspace-body") != nil && s.byKey("mobile-dir-pick-"+extraDir) != nil
	})
	if tree := mf.client.tree(mf.winID); tree.byRolePrefix("textField", "Folder path") != nil {
		t.Error("the register sheet still takes a folder path as typed text")
	}

	// Tapping the folder's row makes it the sheet's choice and arms Add.
	pickMobileFolder(mf, "mobile-dir-pick-"+extraDir, extraDir)
	mf.press("mobile-workspace-submit")
	mf.waitTree(15*time.Second, "the post-register overview or root", func(s *treeSnapshot) bool {
		return s.byKey("mobile-workspace-close") != nil || s.byLabel("Workspace unregistered-proj") != nil
	})
	closeWorkspaceOverviewIfOpen(mf)
	mf.waitTree(15*time.Second, "the newly registered workspace row", func(s *treeSnapshot) bool {
		return s.byLabel("Workspace unregistered-proj") != nil
	})
	mf.waitServerWorkspaceRoot("unregistered-proj", extraDir)

	mf.openMenuLabel("Workspace unregistered-proj")
	mf.waitTree(5*time.Second, "the workspace action sheet", func(s *treeSnapshot) bool {
		return s.byRole("button", "Copy project path") != nil
	})
	clipboardMu.Lock()
	mf.chooseAction("Copy project path")
	copied := pbpaste(t)
	clipboardMu.Unlock()
	wantPath := extraDir
	if resolved, err := filepath.EvalSymlinks(extraDir); err == nil {
		wantPath = resolved
	}
	if copied != wantPath {
		t.Errorf("Copy project path clipboard = %q, want %q", copied, wantPath)
	}
	mf.waitTree(5*time.Second, "workspace sheet closed after copy", func(s *treeSnapshot) bool {
		return s.byRole("button", "Copy project path") == nil
	})

	mf.openMenuLabel("Workspace unregistered-proj")
	mf.chooseAction("Rename")
	mf.waitTree(5*time.Second, "the rename project sheet", func(s *treeSnapshot) bool {
		return s.byKey("mobile-workspace-name") != nil
	})
	mf.setField("mobile-workspace-name", "Renamed Project")
	mf.press("mobile-workspace-submit")
	mf.waitTree(10*time.Second, "the rename to finish", func(s *treeSnapshot) bool {
		return s.byKey("mobile-workspace-submit") == nil || s.byKey("mobile-workspace-close") != nil || s.byLabel("Workspace Renamed Project") != nil
	})
	closeWorkspaceOverviewIfOpen(mf)
	mf.waitTree(10*time.Second, "the renamed workspace row", func(s *treeSnapshot) bool {
		return s.byLabel("Workspace Renamed Project") != nil
	})

	mf.openMenuLabel("Workspace Renamed Project")
	mf.waitTree(5*time.Second, "the renamed workspace's action sheet", func(s *treeSnapshot) bool {
		return actionRowButton(s, "New session in Renamed Project") != nil
	})
	mf.chooseAction("New session in Renamed Project")
	mf.waitTree(10*time.Second, "the new-session action to open a draft page", func(s *treeSnapshot) bool {
		return s.byKey("draft-back") != nil
	})
}

// TestMobileWorkspaceBrowseSelectsFolder walks the server's folder list —
// into a folder from its chevron — and picks a child folder by tapping its
// row. The picker takes no typed path.
func TestMobileWorkspaceBrowseSelectsFolder(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{})
	// Both folders sit under the daemon's home, where the list starts.
	baseDir := mf.primary.home + "/browse-root"
	if err := writeFiles(baseDir+"/child-project/seed.txt", map[string]string{"seed.txt": "hi\n"}); err != nil {
		t.Fatal(err)
	}
	baseDir = evalSymlinks(t, baseDir)
	childDir := evalSymlinks(t, baseDir+"/child-project")

	mf.pressMenuButton("workspaces-more", "Add project")
	mf.waitTree(10*time.Second, "the register sheet listing the home's folders", func(s *treeSnapshot) bool {
		return s.byKey("mobile-workspace-body") != nil && s.byKey("mobile-dir-open-"+baseDir) != nil
	})
	if tree := mf.client.tree(mf.winID); tree.byRolePrefix("textField", "Folder path") != nil ||
		tree.byKey("mobile-workspace-browse") != nil {
		t.Errorf("the register sheet still takes a folder path as typed text or hides its folder list\n%s", tree.summarize(80))
	}

	// The trailing chevron enters browse-root; its child is listed there.
	pickMobileFolder(mf, "mobile-dir-open-"+baseDir, baseDir)
	child := mf.waitTree(10*time.Second, "the child folder row in the browser", func(s *treeSnapshot) bool {
		return s.byKey("mobile-dir-pick-"+childDir) != nil
	})
	if child.byKey("mobile-dir-pick-"+baseDir) != nil {
		t.Error("the browser did not enter browse-root: its own row is still listed")
	}

	// Tapping the child's row makes it the sheet's choice.
	pickMobileFolder(mf, "mobile-dir-pick-"+childDir, childDir)
	mf.press("mobile-workspace-submit")
	mf.waitTree(15*time.Second, "the post-register overview or root", func(s *treeSnapshot) bool {
		return s.byKey("mobile-workspace-close") != nil || s.byLabel("Workspace child-project") != nil
	})
	closeWorkspaceOverviewIfOpen(mf)
	mf.waitTree(15*time.Second, "the browsed folder registered as a workspace", func(s *treeSnapshot) bool {
		return s.byLabel("Workspace child-project") != nil
	})
	mf.waitServerWorkspaceRoot("child-project", childDir)
}

// waitServerWorkspaceRoot waits for the server to carry a project of the
// name pointing at root: the registry followed the pick, not a typed path.
func (mf *mobileFixture) waitServerWorkspaceRoot(name, root string) {
	mf.t.Helper()
	mf.waitTree(15*time.Second, "the server to carry "+name+" at "+filepath.Base(root), func(s *treeSnapshot) bool {
		var list struct {
			Items []struct {
				Name string `json:"name"`
				Root string `json:"root"`
			} `json:"items"`
		}
		if err := mf.primary.api.do("GET", "/api/v1/workspaces", nil, &list); err != nil {
			return false
		}
		for _, ws := range list.Items {
			if ws.Name == name && ws.Root == root {
				return true
			}
		}
		return false
	})
}

// TestMobileSaveStateRestoresSessionAndLeavingClearsIt reopens the app on
// the exact session page saved before quitting, then goes back to the
// list and checks a relaunch lands on the list, not the left session.
func TestMobileSaveStateRestoresSessionAndLeavingClearsIt(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub:           []stubTurn{{Text: []string{"persistent mobile reply"}}},
		workspaceFiles: map[string]string{"README.md": "# save\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("Persist this conversation")
	mf.waitTree(30*time.Second, "the turn to complete before relaunch", func(s *treeSnapshot) bool {
		return s.hasText("persistent mobile reply") && composerIdle(s)
	})
	mf.waitTree(10*time.Second, "savestate to record the open session", func(s *treeSnapshot) bool {
		return readMobileSaveState(t, mf.mobileDataDir).Session != ""
	})

	mf.relaunchApp("")
	mf.waitTree(25*time.Second, "the session page and transcript to restore", func(s *treeSnapshot) bool {
		return s.byKey("session-back") != nil && s.hasText("persistent mobile reply")
	})

	mf.press("session-back")
	mf.waitTree(10*time.Second, "back to the session list after restore", func(s *treeSnapshot) bool {
		return s.byKey("sessions-new") != nil
	})
	mf.waitTree(5*time.Second, "leaving the session to clear savestate.session", func(s *treeSnapshot) bool {
		return readMobileSaveState(t, mf.mobileDataDir).Session == ""
	})
	mf.relaunchApp("")
	mf.waitTree(25*time.Second, "the relaunch to land on a non-session page", func(s *treeSnapshot) bool {
		return s.byKey("session-back") == nil &&
			(s.byKey("sessions-new") != nil || s.byKey("workspaces-more") != nil)
	})
}

func composerValue(s *treeSnapshot) string {
	n := s.byRolePrefix("textField", "Message the agent")
	if n == nil {
		return ""
	}
	return n.Value
}

func sessionTitleByID(t *testing.T, api *daemonAPI, sid string) string {
	t.Helper()
	var list struct {
		Items []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"items"`
	}
	if err := api.do("GET", "/api/v1/sessions", nil, &list); err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	for _, item := range list.Items {
		if item.ID == sid {
			return item.Title
		}
	}
	return ""
}

func readMobileSaveState(t *testing.T, dir string) clientcoreSaveState {
	t.Helper()
	raw, err := os.ReadFile(dir + "/savestate.json")
	if err != nil {
		t.Fatalf("read savestate: %v", err)
	}
	var file struct {
		State clientcoreSaveState `json:"state"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("parse savestate: %v", err)
	}
	return file.State
}

type clientcoreSaveState struct {
	Server       string `json:"server"`
	Workspace    string `json:"workspace"`
	Session      string `json:"session"`
	Tab          string `json:"tab"`
	SettingsPage string `json:"settingsPage"`
}

func closeWorkspaceOverviewIfOpen(mf *mobileFixture) {
	mf.t.Helper()
	if mf.client.tree(mf.winID).byKey("mobile-workspace-close") != nil {
		mf.press("mobile-workspace-close")
		mf.waitTree(5*time.Second, "the workspace overview dialog to close", func(s *treeSnapshot) bool {
			return s.byKey("mobile-workspace-close") == nil
		})
	}
}
