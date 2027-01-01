package worktree_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/worktree"
)

// git runs one git command in dir and returns its trimmed output.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", name, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// initRepo returns a repository with one committed file and an ignore file
// that hides the paths a worktree include test cares about.
func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "--quiet")
	writeFile(t, dir, "tracked.txt", "tracked\n")
	writeFile(t, dir, ".gitignore", ".env\nconfig/\nignored/\nnode_modules/\n")
	git(t, dir, "add", "tracked.txt", ".gitignore")
	git(t, dir, "commit", "--quiet", "-m", "initial")
	return dir
}

// newManager opens a store, registers repo as a workspace, and returns the
// manager with the worktrees root outside the workspace.
func newManager(t *testing.T, repo string) (*worktree.Manager, *state.Store, *state.Workspace, string) {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, repo)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	root := filepath.Join(t.TempDir(), "worktrees")
	manager, err := worktree.New(worktree.Options{Store: store, Dir: root})
	if err != nil {
		t.Fatalf("worktree.New: %v", err)
	}
	return manager, store, workspace, root
}

func TestCreateWorktreeCopiesOnlyIncludesAndIsDetached(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)
	writeFile(t, repo, ".env", "SECRET=1\n")
	if err := os.Chmod(filepath.Join(repo, ".env"), 0o600); err != nil {
		t.Fatalf("chmod .env: %v", err)
	}
	writeFile(t, repo, "config/data.json", `{"copied":true}`)
	writeFile(t, repo, "ignored/only.txt", "not copied\n")
	writeFile(t, repo, "node_modules/pkg/index.js", "not copied\n")
	writeFile(t, repo, ".worktreeinclude", ".env\nconfig/\n")
	manager, store, workspace, _ := newManager(t, repo)

	created, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "feature", Base: ""})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if created.Branch != "" || created.CommitSHA != git(t, repo, "rev-parse", "HEAD") {
		t.Errorf("Branch/Commit = %q/%q, want detached at HEAD", created.Branch, created.CommitSHA)
	}
	if created.State != state.WorktreeStateReady || created.SessionID != "" {
		t.Errorf("worktree = %+v, want a ready unbound row", *created)
	}
	relative, err := filepath.Rel(workspace.Root, created.Path)
	if err != nil {
		t.Fatalf("locate worktree: %v", err)
	}
	if relative == "." || !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		t.Errorf("worktree path %q is inside the workspace root %q", created.Path, workspace.Root)
	}

	if got := readWorktreeFile(t, created.Path, "tracked.txt"); got != "tracked\n" {
		t.Errorf("tracked.txt = %q, want the checked-out file", got)
	}
	if got := readWorktreeFile(t, created.Path, ".env"); got != "SECRET=1\n" {
		t.Errorf(".env = %q, want the included file", got)
	}
	if got := readWorktreeFile(t, created.Path, "config/data.json"); got != `{"copied":true}` {
		t.Errorf("config/data.json = %q, want the included directory tree", got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(created.Path, ".env"))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf(".env mode = %v, %v; want 0600", info, err)
		}
	}
	for _, absent := range []string{"ignored/only.txt", "node_modules/pkg/index.js"} {
		if _, err := os.Stat(filepath.Join(created.Path, absent)); err == nil {
			t.Errorf("%s was copied but is not a .worktreeinclude match", absent)
		}
	}

	list := git(t, repo, "worktree", "list", "--porcelain")
	slashPath := filepath.ToSlash(created.Path)
	if !strings.Contains(list, slashPath) {
		t.Errorf("git worktree list does not name %q:\n%s", slashPath, list)
	}
	if strings.Contains(list, "locked") {
		t.Errorf("worktree must not be git-locked so Agent git commands can manage it:\n%s", list)
	}
	row, err := store.GetWorktree(ctx, created.ID)
	if err != nil || row.State != state.WorktreeStateReady {
		t.Errorf("stored worktree = %+v, %v; want ready", row, err)
	}
}

func readWorktreeFile(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

func TestCreateWorktreeRejectsNonGitWorkspaces(t *testing.T) {
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	manager, err := worktree.New(worktree.Options{Store: store, Dir: filepath.Join(t.TempDir(), "worktrees")})
	if err != nil {
		t.Fatalf("worktree.New: %v", err)
	}
	if _, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "feature", Base: ""}); !errors.Is(err, worktree.ErrNotGit) {
		t.Errorf("Create in a non-Git workspace = %v, want ErrNotGit", err)
	}
}

func TestCreateWorktreeValidatesNamesAndSuffixesCollisions(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)
	manager, _, workspace, _ := newManager(t, repo)

	for _, name := range []string{".", "..", "../escape", "bad/name", "-leading", "bad name",
		strings.Repeat("a", 49)} {
		if _, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: name, Base: ""}); !errors.Is(err, worktree.ErrInvalidName) {
			t.Errorf("Create(%q) = %v, want ErrInvalidName", name, err)
		}
	}
	if _, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "feature", Base: "no-such-ref"}); !errors.Is(err, worktree.ErrInvalidBase) {
		t.Errorf("Create with an invalid base = %v, want ErrInvalidBase", err)
	}

	first, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "feature", Base: "HEAD"})
	if err != nil {
		t.Fatalf("Create first: %v", err)
	}
	second, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "feature", Base: ""})
	if err != nil {
		t.Fatalf("Create second: %v", err)
	}
	if second.Name != "feature-2" || second.Branch != "" {
		t.Errorf("second name/branch = %q/%q, want feature-2 and detached", second.Name, second.Branch)
	}
	if first.Path == second.Path {
		t.Errorf("collision reused path %q", first.Path)
	}

	// A name at the length limit still gets a suffix.
	long := strings.Repeat("a", 48)
	if _, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: long, Base: ""}); err != nil {
		t.Fatalf("Create long name: %v", err)
	}
	longer, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: long, Base: ""})
	if err != nil {
		t.Fatalf("Create long name collision: %v", err)
	}
	if len(longer.Name) > 48 || !strings.HasSuffix(longer.Name, "-2") || longer.Branch != "" {
		t.Errorf("long collision = %q, want a name suffix within 48 bytes and no branch", longer.Name)
	}
}

func TestDeleteWorktreeRequiresForceWhenDirtyAndLeavesTheRepositoryAlone(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)
	manager, store, workspace, _ := newManager(t, repo)
	created, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "feature", Base: ""})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	beforeStatus := git(t, repo, "status", "--porcelain")
	beforeHead := git(t, repo, "rev-parse", "HEAD")

	writeFile(t, created.Path, "tracked.txt", "dirty\n")
	writeFile(t, created.Path, "untracked.txt", "untracked\n")
	if err := manager.Delete(ctx, created.ID, false); !errors.Is(err, worktree.ErrDirty) {
		t.Fatalf("Delete dirty without force = %v, want ErrDirty", err)
	}
	if _, err := os.Stat(created.Path); err != nil {
		t.Errorf("dirty worktree was removed without force: %v", err)
	}
	if _, err := store.GetWorktree(ctx, created.ID); err != nil {
		t.Errorf("dirty worktree row disappeared without force: %v", err)
	}

	if err := manager.Delete(ctx, created.ID, true); err != nil {
		t.Fatalf("Delete with force: %v", err)
	}
	if _, err := os.Stat(created.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("worktree path still exists after force delete: %v", err)
	}
	if _, err := store.GetWorktree(ctx, created.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("worktree row after force delete = %v, want ErrNotFound", err)
	}
	if after := readWorktreeFile(t, repo, "tracked.txt"); after != "tracked\n" {
		t.Errorf("repository file = %q, want the untouched committed content", after)
	}
	if got := git(t, repo, "status", "--porcelain"); got != beforeStatus {
		t.Errorf("repository status changed from %q to %q", beforeStatus, got)
	}
	if got := git(t, repo, "rev-parse", "HEAD"); got != beforeHead {
		t.Errorf("repository HEAD changed from %q to %q", beforeHead, got)
	}

	clean, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "clean", Base: ""})
	if err != nil {
		t.Fatalf("Create clean: %v", err)
	}
	if err := manager.Delete(ctx, clean.ID, false); err != nil {
		t.Errorf("Delete clean worktree = %v, want success", err)
	}
}

func TestDeleteWorktreeRefusesASessionBoundWorktree(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)
	manager, store, workspace, _ := newManager(t, repo)
	created, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "feature", Base: ""})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "work")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := store.MoveSession(ctx, session.ID, created.ID); err != nil {
		t.Fatalf("MoveSession: %v", err)
	}
	if err := manager.Delete(ctx, created.ID, true); !errors.Is(err, worktree.ErrInUse) {
		t.Errorf("Delete bound worktree = %v, want ErrInUse", err)
	}
}

func TestCreateWorktreeSkipsSymlinkIncludes(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside-secret\n"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	writeFile(t, repo, ".gitignore", ".env\nconfig/\nignored/\nnode_modules/\nescape\n")
	writeFile(t, repo, ".worktreeinclude", "escape\n")
	manager, store, workspace, _ := newManager(t, repo)

	created, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "feature"})
	if err != nil {
		t.Fatalf("Create with a symlink include (symlinks must be skipped) = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(created.Path, "escape")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("symlink include was materialized in worktree: %v", err)
	}
	if got := readWorktreeFile(t, repo, "escape"); got != "outside-secret\n" {
		t.Errorf("outside file changed: %q", got)
	}
	_ = store
}

func TestCreateWorktreeAndReconcileDoNotRunRepositoryPrograms(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)
	markers := filepath.Join(t.TempDir(), "markers")
	if err := os.MkdirAll(markers, 0o700); err != nil {
		t.Fatalf("mkdir markers: %v", err)
	}
	marker := func(name string) string {
		return "touch " + filepath.Join(markers, name)
	}
	hooks := filepath.Join(repo, ".git", "hostile-hooks")
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}
	writeFile(t, repo, ".gitattributes", "* filter=evil\n")
	git(t, repo, "add", ".gitattributes")
	git(t, repo, "commit", "--quiet", "-m", "attributes")

	manager, store, workspace, root := newManager(t, repo)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("create worktrees root: %v", err)
	}
	// The manually created worktree is set up while the repository is still
	// benign; only the reconciler and the manager must run under the hostile
	// configuration below.
	manual := filepath.Join(root, "manual")
	git(t, repo, "worktree", "add", "--no-checkout", "--detach", "--", manual, "HEAD")

	for _, hook := range []string{"post-checkout", "post-index-change", "post-merge", "reference-transaction"} {
		writeFile(t, hooks, hook, "#!/bin/sh\n"+marker("hook-"+hook)+"\n")
		if err := os.Chmod(filepath.Join(hooks, hook), 0o755); err != nil {
			t.Fatalf("chmod hook: %v", err)
		}
	}
	git(t, repo, "config", "core.hooksPath", hooks)
	git(t, repo, "config", "core.fsmonitor", marker("fsmonitor"))
	git(t, repo, "config", "filter.evil.smudge", marker("filter-smudge")+"; cat")
	git(t, repo, "config", "filter.evil.clean", marker("filter-clean")+"; cat")
	git(t, repo, "config", "filter.evil.process", marker("filter-process"))
	git(t, repo, "config", "filter.evil.required", "true")
	git(t, repo, "config", "diff.external", marker("diff-external"))
	git(t, repo, "config", "credential.helper", "!"+marker("credential"))
	git(t, repo, "config", "gpg.program", marker("gpg"))

	created, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "feature", Base: ""})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got := readWorktreeFile(t, created.Path, "tracked.txt"); got != "tracked\n" {
		t.Errorf("tracked.txt = %q, want the repository content", got)
	}
	// A deletion also inspects the worktree for changes; it must not run the
	// hostile status hooks either.
	deletable, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "deletable", Base: ""})
	if err != nil {
		t.Fatalf("Create deletable: %v", err)
	}
	writeFile(t, deletable.Path, "dirty.txt", "dirty\n")
	if err := manager.Delete(ctx, deletable.ID, true); err != nil {
		t.Fatalf("Delete under hostile config: %v", err)
	}

	// A recorded worktree whose directory vanished is the other orphan shape.
	if err := os.RemoveAll(created.Path); err != nil {
		t.Fatalf("remove worktree directory: %v", err)
	}
	orphans, err := manager.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	kinds := map[string]bool{}
	for _, orphan := range orphans {
		kinds[orphan.Kind] = true
	}
	if !kinds[worktree.OrphanUnrecorded] {
		t.Errorf("orphans = %+v, want an unrecorded worktree", orphans)
	}
	if kinds[worktree.OrphanMissingDirectory] {
		t.Errorf("orphans = %+v, want missing-directory DB row cleaned up before reporting", orphans)
	}

	entries, err := os.ReadDir(markers)
	if err != nil {
		t.Fatalf("read markers: %v", err)
	}
	for _, entry := range entries {
		t.Errorf("repository program ran and wrote marker %q", entry.Name())
	}
	if rows, err := store.ListWorktrees(ctx, workspace.ID); err != nil || len(rows) != 0 {
		t.Errorf("reconcile stale-row metadata cleanup left rows = %+v, %v; want none (files untouched)", rows, err)
	}
	if got := readWorktreeFile(t, repo, "tracked.txt"); got != "tracked\n" {
		t.Errorf("main checkout tracked.txt changed: %q", got)
	}
}

func TestDeleteWorktreeRefusesASecondSessionWorkingInTheDirectory(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)
	manager, store, workspace, _ := newManager(t, repo)
	created, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "feature"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	other, err := store.CreateSessionAt(ctx, workspace.ID, created.Path, created.Path, "other")
	if err != nil {
		t.Fatalf("CreateSessionAt: %v", err)
	}
	_ = other
	if err := manager.Delete(ctx, created.ID, true); !errors.Is(err, worktree.ErrInUse) {
		t.Fatalf("Delete with another session working there = %v, want ErrInUse", err)
	}
	if _, err := os.Stat(created.Path); err != nil {
		t.Errorf("worktree was removed while a session still works in it: %v", err)
	}
}

func TestCreateWorktreeRefusesARootInsideTheWorkspace(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, repo)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	root := filepath.Join(repo, "nested", "worktrees")
	manager, err := worktree.New(worktree.Options{Store: store, Dir: root})
	if err != nil {
		t.Fatalf("worktree.New: %v", err)
	}

	if _, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "feature", Base: ""}); !errors.Is(err, worktree.ErrRootInsideWorkspace) {
		t.Fatalf("Create with a root inside the workspace = %v, want ErrRootInsideWorkspace", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("worktrees root was created inside the workspace: %v", err)
	}
	if status := git(t, repo, "status", "--porcelain"); status != "" {
		t.Errorf("repository status after a refused create = %q, want clean", status)
	}
	if rows, err := store.ListWorktrees(ctx, workspace.ID); err != nil || len(rows) != 0 {
		t.Errorf("worktrees after a refused create = %+v, %v; want none", rows, err)
	}
}
