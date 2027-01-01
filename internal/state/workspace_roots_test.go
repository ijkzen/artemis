package state_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
)

func mkdirSub(t *testing.T, parent, name string) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

// TestCreateWorkspaceMultiRootRules protects canonical dedup, primary
// selection, 0-root creation, non-existent rejection, and name uniqueness.
func TestCreateWorkspaceMultiRootRules(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	base := t.TempDir()
	dirA := mkdirSub(t, base, "alpha")
	dirB := mkdirSub(t, base, "beta")
	dirC := mkdirSub(t, base, "gamma")

	ws, err := store.CreateWorkspace(ctx, state.WorkspaceCreate{
		Roots:       []string{dirB, dirA, dirB},
		PrimaryRoot: dirA,
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if ws.Root != dirA {
		t.Errorf("Root = %q, want primary %q", ws.Root, dirA)
	}
	wantRoots := []state.WorkspaceRoot{{Root: dirB, IsPrimary: false}, {Root: dirA, IsPrimary: true}}
	if !reflect.DeepEqual(ws.Roots, wantRoots) {
		t.Errorf("Roots = %+v, want ordered dedup %+v", ws.Roots, wantRoots)
	}
	if ws.Name != filepath.Base(dirB) || ws.CustomName {
		t.Errorf("auto name = %q (custom=%v), want basename of first root %q", ws.Name, ws.CustomName, filepath.Base(dirB))
	}

	// Two roots with the same basename in different parents produce the same
	// auto name -> server suffixes (2), and a project can reuse another's root.
	sharedAlpha, err := store.CreateWorkspace(ctx, state.WorkspaceCreate{Roots: []string{dirA}})
	if err != nil {
		t.Fatalf("CreateWorkspace sharing dirA: %v", err)
	}
	if sharedAlpha.ID == ws.ID || sharedAlpha.Root != dirA {
		t.Fatalf("shared root project = %+v, want new ID sharing %s", sharedAlpha, dirA)
	}
	sharedAlpha2, err := store.CreateWorkspace(ctx, state.WorkspaceCreate{Roots: []string{dirA}})
	if err != nil {
		t.Fatal(err)
	}
	if sharedAlpha2.Name == sharedAlpha.Name || sharedAlpha2.Name != sharedAlpha.Name+" (2)" {
		t.Errorf("auto names = %q then %q, want (2) suffix on collision", sharedAlpha.Name, sharedAlpha2.Name)
	}

	zero, err := store.CreateWorkspace(ctx, state.WorkspaceCreate{
		Roots:       []string{},
		DefaultName: "Empty Project",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace 0-root: %v", err)
	}
	if zero.Root != "" || len(zero.Roots) != 0 || zero.Name != "Empty Project" || zero.CustomName {
		t.Errorf("0-root workspace = %+v, want empty roots and default name without custom flag", zero)
	}
	zero2, err := store.CreateWorkspace(ctx, state.WorkspaceCreate{Roots: []string{}})
	if err != nil || zero2.Name != state.DefaultProjectName {
		t.Fatalf("0-root default name = %+v, %v", zero2, err)
	}

	if _, err := store.CreateWorkspace(ctx, state.WorkspaceCreate{Roots: []string{dirA, filepath.Join(base, "missing")}}); !errors.Is(err, state.ErrRootInvalid) {
		t.Errorf("missing root error = %v, want ErrRootInvalid", err)
	}
	if _, err := store.CreateWorkspace(ctx, state.WorkspaceCreate{Roots: []string{dirA, dirC}, PrimaryRoot: dirB}); !errors.Is(err, state.ErrInvalidPrimaryRoot) {
		t.Errorf("foreign primary error = %v, want ErrInvalidPrimaryRoot", err)
	}
}

// TestUpdateWorkspaceRootsNeverMovesSessionDirectories protects ZCode's rule
// that editing roots/primary never changes session cwd or session ownership.
func TestUpdateWorkspaceRootsNeverMovesSessionDirectories(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	base := t.TempDir()
	dirA := mkdirSub(t, base, "a")
	dirB := mkdirSub(t, base, "b")
	ws, err := store.CreateWorkspace(ctx, state.WorkspaceCreate{Roots: []string{dirA, dirB}})
	if err != nil {
		t.Fatal(err)
	}
	sessA, err := store.CreateSession(ctx, ws.ID, "in A")
	if err != nil {
		t.Fatal(err)
	}
	sessB, err := store.CreateSessionAt(ctx, ws.ID, dirB, "", "in B")
	if err != nil {
		t.Fatal(err)
	}

	// Switch primary to B (keeping A and B in roots, B first). cwd values stay.
	newRoots := []string{dirB, dirA}
	_, updated, err := store.UpdateWorkspace(ctx, ws.ID, state.WorkspaceUpdate{
		BaseRevision: ws.Revision,
		Roots:        &newRoots,
		PrimaryRoot:  &dirB,
	})
	if err != nil {
		t.Fatalf("UpdateWorkspace roots: %v", err)
	}
	if updated.Root != dirB || updated.Revision != ws.Revision+1 || updated.Name != filepath.Base(dirB) {
		t.Errorf("updated = %+v, want primary B, bumped revision and auto name from roots[0]", updated)
	}
	gotA, err := store.GetSession(ctx, sessA.ID)
	if err != nil || gotA.Directory != dirA {
		t.Errorf("session A directory after primary switch = %q (%v), want %q", gotA.Directory, err, dirA)
	}
	gotB, _ := store.GetSession(ctx, sessB.ID)
	if gotB.Directory != dirB {
		t.Errorf("session B directory = %q, want %q", gotB.Directory, dirB)
	}

	// Remove B from roots entirely: session B stays in project at cwd B.
	onlyA := []string{dirA}
	_, afterRemove, err := store.UpdateWorkspace(ctx, ws.ID, state.WorkspaceUpdate{
		BaseRevision: updated.Revision,
		Roots:        &onlyA,
	})
	if err != nil {
		t.Fatalf("remove primary root: %v", err)
	}
	if afterRemove.Root != dirA || len(afterRemove.Roots) != 1 || afterRemove.Roots[0].Root != dirA {
		t.Fatalf("afterRemove = %+v, want sole root A as primary", afterRemove)
	}
	stillB, err := store.GetSession(ctx, sessB.ID)
	if err != nil || stillB.WorkspaceID != ws.ID || stillB.Directory != dirB {
		t.Errorf("session in removed root = %+v (%v), want still in workspace at %q", stillB, err, dirB)
	}
	addForB, err := store.SessionAdditionalDirectories(ctx, afterRemove, stillB)
	if err != nil || !reflect.DeepEqual(addForB, []string{dirA}) {
		t.Errorf("additional dirs for cwd B when roots=[A] = %v (%v), want [%s]", addForB, err, dirA)
	}

	// Custom name survives roots changes; reset to auto restores roots[0] name.
	custom := "Pinned Name"
	_, customWS, err := store.UpdateWorkspace(ctx, afterRemove.ID, state.WorkspaceUpdate{BaseRevision: afterRemove.Revision, Name: &custom})
	if err != nil {
		t.Fatal(err)
	}
	emptyRoots := []string{}
	_, zeroWS, err := store.UpdateWorkspace(ctx, customWS.ID, state.WorkspaceUpdate{BaseRevision: customWS.Revision, Roots: &emptyRoots})
	if err != nil || zeroWS.Name != "Pinned Name" || !zeroWS.CustomName || zeroWS.Root != "" {
		t.Errorf("0-root with custom name = %+v (%v)", zeroWS, err)
	}
	_, againZero, err := store.UpdateWorkspace(ctx, zeroWS.ID, state.WorkspaceUpdate{BaseRevision: zeroWS.Revision})
	if err != nil || againZero.Revision != zeroWS.Revision {
		t.Errorf("no-op roots update bumped revision: %+v (%v)", againZero, err)
	}
}

// TestEnsureProjectPrimaryRootInitializesZeroRootOnce protects lazy default
// directory creation and verifies a missing configured root is never recreated.
func TestEnsureProjectPrimaryRootInitializesZeroRootOnce(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	zero, err := store.CreateWorkspace(ctx, state.WorkspaceCreate{Roots: []string{}, Name: "Solo Zero"})
	if err != nil {
		t.Fatal(err)
	}
	ws, created, err := store.EnsureProjectPrimaryRoot(ctx, zero.ID)
	if err != nil || !created {
		t.Fatalf("EnsureProjectPrimaryRoot = created=%v, %v", created, err)
	}
	wantDir := filepath.Join(store.Dir, "workspaces", zero.ID)
	if ws.Root == "" {
		t.Fatal("expected non-empty default root")
	}
	if _, err := os.Stat(wantDir); err != nil {
		t.Fatalf("default directory was not created: %v", err)
	}
	if ws.Name != "Solo Zero" {
		t.Errorf("initialized project name = %q, want unchanged %q", ws.Name, "Solo Zero")
	}
	again, createdAgain, err := store.EnsureProjectPrimaryRoot(ctx, zero.ID)
	if err != nil || createdAgain || again.Revision != ws.Revision || again.Root != ws.Root {
		t.Errorf("second ensure = %+v (created=%v, %v), want no-op at same root/revision", again, createdAgain, err)
	}

	// A configured root that gets deleted on disk is never recreated.
	present := mkdirSub(t, t.TempDir(), "present")
	oneRoot, err := store.CreateWorkspace(ctx, state.WorkspaceCreate{Roots: []string{present}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(present); err != nil {
		t.Fatal(err)
	}
	_, createdMissing, err := store.EnsureProjectPrimaryRoot(ctx, oneRoot.ID)
	if err != nil || createdMissing {
		t.Fatalf("ensure on missing configured root = created=%v, %v", createdMissing, err)
	}
	if _, statErr := os.Stat(present); !os.IsNotExist(statErr) {
		t.Fatalf("store recreated a deleted primary root (stat err = %v)", statErr)
	}
}

// TestAdditionalDirectoriesMappingAndWorktreeRules protects ZCode's root
// subtraction and worktree mapping rules with real directories.
func TestAdditionalDirectoriesMappingAndWorktreeRules(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	src := mkdirSub(t, base, "repo")
	sub := mkdirSub(t, src, "sub")
	other := mkdirSub(t, base, "other")
	wtRoot := mkdirSub(t, base, "wt-checkout")
	wtSub := mkdirSub(t, wtRoot, "sub")
	missingMapped := filepath.Join(src, "not-checked-out")

	ordinary := state.AdditionalDirectories([]string{src, other, src}, other, "", "")
	if !reflect.DeepEqual(ordinary, []string{src}) {
		t.Errorf("ordinary additional dirs = %v, want [%s]", ordinary, src)
	}

	roots := []string{src, sub, missingMapped, other}
	// cwd = worktreeRoot itself: sourceRoot maps to worktreeRoot (= cwd -> excluded),
	// sub maps to wtSub, missingMapped's target missing -> excluded, other kept.
	got := state.AdditionalDirectories(roots, wtRoot, wtRoot, src)
	if !reflect.DeepEqual(got, []string{wtSub, other}) {
		t.Errorf("worktree additional dirs = %v, want [%s %s]", got, wtSub, other)
	}
	// cwd inside a worktree subdir: worktreeRoot itself is a valid additional dir.
	gotSub := state.AdditionalDirectories([]string{src, other}, wtSub, wtRoot, src)
	if !reflect.DeepEqual(gotSub, []string{wtRoot, other}) {
		t.Errorf("worktree subdir cwd additional dirs = %v, want [%s %s]", gotSub, wtRoot, other)
	}
}

func TestDeleteWorkspaceCascadesWorkspaceRoots(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	dirA := t.TempDir()
	dirB := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dirB); err == nil {
		dirB = resolved
	}
	ws, err := store.CreateWorkspace(ctx, state.WorkspaceCreate{Roots: []string{dirA, dirB}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteWorkspace(ctx, ws.ID); err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(dirA); statErr != nil {
		t.Errorf("DeleteWorkspace removed a root directory from disk: %v", statErr)
	}
	// Recreate a workspace with the same roots after hard delete: no residue.
	reborn, err := store.CreateWorkspace(ctx, state.WorkspaceCreate{Roots: []string{dirB}})
	if err != nil {
		t.Fatalf("recreate after hard delete: %v", err)
	}
	if reborn.Root != dirB || len(reborn.Roots) != 1 {
		t.Errorf("reborn = %+v, want clean single root", reborn)
	}
}
