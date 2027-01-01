//go:build e2e

package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func worktreeGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.com",
		"GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.com",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func canonicalDir(t *testing.T, p string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatalf("EvalSymlinks(%s): %v", p, err)
	}
	return resolved
}

// findDetachedManagedWorktree locates a linked worktree listed by git that is
// NOT the main checkout and runs on a detached HEAD (no `branch` line).
func findDetachedManagedWorktree(t *testing.T, mainRoot string) string {
	t.Helper()
	mainCanon := canonicalDir(t, mainRoot)
	out := worktreeGit(t, mainRoot, "worktree", "list", "--porcelain")
	for _, block := range strings.Split(out, "\n\n") {
		var path string
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "worktree ") {
				path = strings.TrimPrefix(line, "worktree ")
			}
		}
		if path == "" {
			continue
		}
		canon, err := filepath.EvalSymlinks(path)
		if err != nil || canon == mainCanon {
			continue
		}
		if strings.Contains(block, "\ndetached") && !strings.Contains(block, "\nbranch ") {
			return canon
		}
	}
	return ""
}

type sessionListJSON struct {
	Items []struct {
		ID          string `json:"id"`
		WorkspaceID string `json:"workspaceID"`
		Directory   string `json:"directory"`
	} `json:"items"`
}

func findSessionInDir(t *testing.T, api *daemonAPI, wantDirPrefix string) (string, string) {
	t.Helper()
	prefixCanon := canonicalDir(t, wantDirPrefix)
	var list sessionListJSON
	if err := api.do("GET", "/api/v1/sessions?limit=50", nil, &list); err != nil {
		t.Fatalf("GET /sessions: %v", err)
	}
	for _, s := range list.Items {
		if s.Directory == prefixCanon || strings.HasPrefix(s.Directory, prefixCanon+string(filepath.Separator)) {
			return s.ID, s.Directory
		}
	}
	return "", ""
}

func worktreeToggleNode(s *treeSnapshot) *treeNode {
	if n := s.byKey("worktree-toggle"); n != nil {
		return n
	}
	if n := s.byRole("checkBox", "worktree"); n != nil {
		return n
	}
	return s.byLabel("worktree")
}

func worktreeBranchPickerNode(s *treeSnapshot) *treeNode {
	if n := s.byKey("worktree-ref-picker"); n != nil {
		return n
	}
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if strings.HasPrefix(n.Label, "worktree") && strings.Contains(n.Role, "utton") {
			return n
		}
	}
	return nil
}

// TestWorktreeDraftE2ECreatesDetachedSessionAndMarker proves through a real
// macOS desktop window, real daemon and real Git that checking worktree and
// picking a branch runs the first prompt in a detached checkout without
// switching the main checkout branch, copies .worktreeinclude ignored files,
// and renders the persistent "Worktree created" marker.
func TestWorktreeDraftE2ECreatesDetachedSessionAndMarker(t *testing.T) {
	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"isolated ", "worktree reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# wt\n", ".gitignore": ".env\n"},
		gitInit:           true,
		registerWorkspace: true,
		stubTitle:         "Worktree E2E Task",
	})

	// Ignored secret and include manifest written after gitInit commit so they
	// are genuinely untracked and git-ignored.
	if err := os.WriteFile(filepath.Join(f.workspace, ".env"), []byte("WT_SECRET=42\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.workspace, ".worktreeinclude"), []byte(".env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	beforeBranch := worktreeGit(t, f.workspace, "branch", "--show-current")
	// Create a feature-start branch that diverges by one commit, then switch
	// main checkout back to beforeBranch so the two starting points differ.
	worktreeGit(t, f.workspace, "checkout", "--quiet", "-b", "feature-start")
	if err := os.WriteFile(filepath.Join(f.workspace, "feature-only.txt"), []byte("only on feature-start\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	worktreeGit(t, f.workspace, "add", "feature-only.txt")
	worktreeGit(t, f.workspace, "commit", "--quiet", "-m", "feature-only commit")
	featureSHA := worktreeGit(t, f.workspace, "rev-parse", "HEAD")
	worktreeGit(t, f.workspace, "checkout", "--quiet", beforeBranch)

	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.waitTree(15*time.Second, "worktree toggle visible on Git draft", func(s *treeSnapshot) bool {
		return worktreeToggleNode(s) != nil
	})
	// Default off: no branch picker yet.
	// Verify default off directly from a fresh tree read.
	if s := f.client.tree(f.winID); worktreeBranchPickerNode(s) != nil {
		t.Fatal("branch picker visible before toggling worktree on")
	}

	toggleSnap := f.client.tree(f.winID)
	f.pressNode(worktreeToggleNode(toggleSnap))
	f.waitTree(10*time.Second, "branch picker capsule after checking worktree", func(s *treeSnapshot) bool {
		return worktreeBranchPickerNode(s) != nil
	})

	// Open branch dropdown and pick feature-start.
	pickerSnap := f.client.tree(f.winID)
	f.pressNode(worktreeBranchPickerNode(pickerSnap))
	f.waitTree(10*time.Second, "feature-start menu item", func(s *treeSnapshot) bool {
		return menuItemByLabel(s, "feature-start") != nil
	})
	f.pressNode(menuItemByLabel(f.client.tree(f.winID), "feature-start"))
	f.waitTree(10*time.Second, "branch capsule showing feature-start", func(s *treeSnapshot) bool {
		return s.hasText("feature-start") && worktreeBranchPickerNode(s) != nil
	})

	f.typeComposer("Create an isolated task")
	f.press("primary-send")

	// Progress or session page leads to persistent marker + model reply.
	f.waitTree(45*time.Second, "persistent Worktree created marker and model reply", func(s *treeSnapshot) bool {
		return (s.byLabel("Worktree created") != nil || s.hasText("Worktree created")) && s.hasText("worktree reply")
	})

	// Marker card expands to show checkout path on disk.
	mSnap := f.client.tree(f.winID)
	var markerBtn *treeNode
	for i := range mSnap.Nodes {
		n := &mSnap.Nodes[i]
		if strings.HasPrefix(n.keyString, "worktree-marker-btn") || (strings.Contains(n.Role, "utton") && n.Label == "Worktree created") {
			markerBtn = n
			break
		}
	}
	if markerBtn != nil {
		f.pressNode(markerBtn)
		f.waitTree(10*time.Second, "expanded marker shows worktree checkout path", func(s *treeSnapshot) bool {
			return s.hasText(filepath.Join("worktrees", ""))
		})
	}

	wtPath := findDetachedManagedWorktree(t, f.workspace)
	if wtPath == "" {
		t.Fatalf("git worktree list has no detached linked worktree; main branch still %q", worktreeGit(t, f.workspace, "branch", "--show-current"))
	}
	if got := worktreeGit(t, f.workspace, "branch", "--show-current"); got != beforeBranch {
		t.Errorf("main checkout branch changed from %q to %q", beforeBranch, got)
	}
	if got := worktreeGit(t, wtPath, "branch", "--show-current"); got != "" {
		t.Errorf("worktree branch = %q, want detached empty", got)
	}
	if got := worktreeGit(t, wtPath, "rev-parse", "HEAD"); got != featureSHA {
		t.Errorf("worktree HEAD = %s, want selected feature-start commit %s", got, featureSHA)
	}
	if _, err := os.Stat(filepath.Join(wtPath, "feature-only.txt")); err != nil {
		t.Errorf("worktree missing feature-only.txt from selected base branch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.workspace, "feature-only.txt")); !os.IsNotExist(err) {
		t.Errorf("main checkout gained feature-only.txt from worktree branch: %v", err)
	}
	envData, err := os.ReadFile(filepath.Join(wtPath, ".env"))
	if err != nil || string(envData) != "WT_SECRET=42\n" {
		t.Errorf(".worktreeinclude .env not copied into worktree: %q, %v", envData, err)
	}
	sid, dir := findSessionInDir(t, f.api, wtPath)
	if sid == "" {
		t.Fatalf("daemon has no session running inside worktree %s", wtPath)
	}
	t.Logf("worktree e2e session=%s directory=%s", sid, dir)
}

// TestMobileWorktreeDraftE2ECreatesSessionInWorktree proves the mobile shell
// also creates worktree sessions from its draft and shows the marker card.
func TestMobileWorktreeDraftE2ECreatesSessionInWorktree(t *testing.T) {
	mf := startMobile(t, mobileOptions{
		stub:           []stubTurn{{Text: []string{"mobile ", "worktree reply"}}},
		workspaceFiles: map[string]string{"README.md": "# m\n", ".gitignore": ".env\n"},
		gitInit:        true,
	})
	wsRoot := mf.primary.workspace.Root
	if err := os.WriteFile(filepath.Join(wsRoot, ".env"), []byte("MOBILE_WT=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsRoot, ".worktreeinclude"), []byte(".env\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.waitTree(15*time.Second, "mobile worktree toggle on draft", func(s *treeSnapshot) bool {
		return worktreeToggleNode(s) != nil
	})
	f := mf.appFixture
	f.pressNode(worktreeToggleNode(f.client.tree(f.winID)))
	mf.waitTree(10*time.Second, "mobile branch picker shown after toggle", func(s *treeSnapshot) bool {
		return worktreeBranchPickerNode(s) != nil
	})
	mf.typeComposer("mobile isolated run")
	mf.press("primary-send")

	mf.waitTree(45*time.Second, "mobile Worktree created marker and reply", func(s *treeSnapshot) bool {
		return (s.byLabel("Worktree created") != nil || s.hasText("Worktree created")) && s.hasText("worktree reply")
	})

	wtPath := findDetachedManagedWorktree(t, wsRoot)
	if wtPath == "" {
		t.Fatal("mobile flow produced no detached worktree in git worktree list")
	}
	envData, err := os.ReadFile(filepath.Join(wtPath, ".env"))
	if err != nil || string(envData) != "MOBILE_WT=1\n" {
		t.Errorf("mobile worktree .worktreeinclude copy mismatch: %q, %v", envData, err)
	}
	sid, _ := findSessionInDir(t, mf.primary.api, wtPath)
	if sid == "" {
		t.Fatalf("mobile daemon has no session directory under worktree %s", wtPath)
	}
	if got := len(mf.sessionIDsList()); got != 1 {
		t.Errorf("mobile session count = %d, want 1 (worktree draft created exactly one)", got)
	}
}
