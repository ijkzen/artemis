package state_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// newStore opens a store in a temporary state directory.
func newStore(t *testing.T) *state.Store {
	t.Helper()
	return openStore(t, t.TempDir())
}

// openStore opens a store at dir and closes it when the test ends. Reopening
// the same dir is how tests model a server restart.
func openStore(t *testing.T, dir string) *state.Store {
	t.Helper()
	store, err := state.Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// registerDir registers a new temporary directory as a workspace.
func registerDir(t *testing.T, store *state.Store) *state.Workspace {
	t.Helper()
	workspace, err := store.RegisterWorkspace(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	return workspace
}

func TestRegisterWorkspaceResolvesTheCanonicalRoot(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	root := t.TempDir()
	workspace, err := store.RegisterWorkspace(context.Background(), filepath.Join(root, "child", ".."))
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}

	want, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if workspace.Root != want {
		t.Errorf("Root = %q, want canonical %q", workspace.Root, want)
	}
	if workspace.Name != filepath.Base(want) {
		t.Errorf("Name = %q, want the base name %q", workspace.Name, filepath.Base(want))
	}
	if !protocol.ValidID(workspace.ID) || !strings.HasPrefix(workspace.ID, protocol.PrefixWorkspace) {
		t.Errorf("ID = %q, want a ws_ prefixed UUIDv7", workspace.ID)
	}
	if workspace.CreatedMs <= 0 {
		t.Errorf("CreatedMs = %d, want a Unix millisecond timestamp", workspace.CreatedMs)
	}

	stored, err := store.GetWorkspace(context.Background(), workspace.ID)
	if err != nil {
		t.Fatalf("GetWorkspace: %v", err)
	}
	if *stored != *workspace {
		t.Errorf("stored = %+v, want %+v", *stored, *workspace)
	}
}

func TestUpdateWorkspaceRenamesRelocatesAndChecksRevision(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	inside := createSession(t, store, workspace.ID, "inside")
	outside := createSession(t, store, workspace.ID, "outside")
	worktree := insertWorktree(t, store, workspace.ID, "feature")
	if _, err := store.MoveSession(ctx, outside.ID, worktree.ID); err != nil {
		t.Fatalf("MoveSession: %v", err)
	}

	alias := "My project"
	_, renamed, err := store.UpdateWorkspace(ctx, workspace.ID, state.WorkspaceUpdate{BaseRevision: 1, Name: &alias})
	if err != nil {
		t.Fatalf("rename workspace: %v", err)
	}
	if renamed.ID != workspace.ID || renamed.Name != alias || renamed.Revision != 2 || !renamed.CustomName {
		t.Fatalf("renamed = %+v, want stable ID, alias, and revision 2", renamed)
	}
	stale := "stale"
	if _, _, err := store.UpdateWorkspace(ctx, workspace.ID, state.WorkspaceUpdate{BaseRevision: 1, Name: &stale}); !errors.Is(err, state.ErrWorkspaceConflict) {
		t.Fatalf("stale update = %v, want ErrWorkspaceConflict", err)
	}

	newRoot := t.TempDir()
	previous, moved, err := store.UpdateWorkspace(ctx, workspace.ID, state.WorkspaceUpdate{BaseRevision: 2, Root: &newRoot})
	if err != nil {
		t.Fatalf("relocate workspace: %v", err)
	}
	canonical, _ := filepath.EvalSymlinks(newRoot)
	if previous.Root != workspace.Root || moved.Root != canonical || moved.Name != alias || moved.Revision != 3 {
		t.Errorf("relocated = %+v, previous = %+v", moved, previous)
	}
	insideAfter, err := store.GetSession(ctx, inside.ID)
	if err != nil || insideAfter.Directory != canonical {
		t.Errorf("inside directory = %q, %v; want %q", insideAfter.Directory, err, canonical)
	}
	outsideAfter, err := store.GetSession(ctx, outside.ID)
	if err != nil || outsideAfter.Directory != worktree.Path {
		t.Errorf("outside directory = %q, %v; want unchanged %q", outsideAfter.Directory, err, worktree.Path)
	}

	reset := ""
	_, resetWorkspace, err := store.UpdateWorkspace(ctx, workspace.ID, state.WorkspaceUpdate{BaseRevision: 3, Name: &reset})
	if err != nil || resetWorkspace.Name != filepath.Base(canonical) || resetWorkspace.CustomName {
		t.Errorf("reset name = %+v, %v", resetWorkspace, err)
	}
}

func TestRegisterWorkspaceRejectsAnAliasOfARoot(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks on Windows needs extra privileges")
	}
	store := newStore(t)
	root := t.TempDir()
	if _, err := store.RegisterWorkspace(context.Background(), root); err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}

	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	_, err := store.RegisterWorkspace(context.Background(), alias)
	if !errors.Is(err, state.ErrWorkspaceExists) {
		t.Fatalf("RegisterWorkspace through a symlink = %v, want ErrWorkspaceExists", err)
	}
}

func TestRegisterWorkspaceRequiresAnExistingDirectory(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	for name, root := range map[string]string{
		"missing": filepath.Join(t.TempDir(), "missing"),
		"file":    file,
		"empty":   "",
	} {
		if _, err := store.RegisterWorkspace(context.Background(), root); !errors.Is(err, state.ErrRootInvalid) {
			t.Errorf("RegisterWorkspace(%s) = %v, want ErrRootInvalid", name, err)
		}
	}
}

func TestGetWorkspaceReportsUnknownIDs(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	_, err := store.GetWorkspace(context.Background(), protocol.NewID(protocol.PrefixWorkspace))
	if !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("GetWorkspace(unknown) = %v, want ErrNotFound", err)
	}
}

func TestListWorkspacesPagesWithAnOpaqueCursor(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	want := []state.Workspace{*registerDir(t, store), *registerDir(t, store), *registerDir(t, store)}

	var got []state.Workspace
	cursor := ""
	pages := 0
	for {
		page, next, err := store.ListWorkspaces(ctx, cursor, 2)
		if err != nil {
			t.Fatalf("ListWorkspaces: %v", err)
		}
		got = append(got, page...)
		pages++
		if next == "" {
			break
		}
		cursor = next
	}
	if pages != 2 || len(got) != len(want) {
		t.Fatalf("listed %d workspaces in %d pages, want %d in 2", len(got), pages, len(want))
	}
	for i := range want {
		if got[i].ID != want[i].ID {
			t.Errorf("workspace %d = %s, want %s in registration order", i, got[i].ID, want[i].ID)
		}
	}
	if _, _, err := store.ListWorkspaces(ctx, "not-a-cursor", 2); !errors.Is(err, state.ErrInvalidCursor) {
		t.Errorf("ListWorkspaces with a malformed cursor = %v, want ErrInvalidCursor", err)
	}
}

func TestListSessionsPagesNewestActivityFirst(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	first := createSession(t, store, workspace.ID, "first")
	second := createSession(t, store, workspace.ID, "second")
	elsewhere := createSession(t, store, registerDir(t, store).ID, "elsewhere")

	// Rename the two oldest sessions, oldest first, so activity order is the
	// reverse of creation order and every timestamp differs.
	time.Sleep(2 * time.Millisecond)
	if _, err := store.RenameSession(ctx, second.ID, "second, renamed"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	if _, err := store.RenameSession(ctx, first.ID, "first, renamed"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}

	wantOrder := []string{first.ID, second.ID, elsewhere.ID}
	all, next, err := store.ListSessions(ctx, "", "", 50)
	if err != nil || next != "" {
		t.Fatalf("ListSessions = %d items, cursor %q, %v; want one page", len(all), next, err)
	}
	if len(all) != len(wantOrder) {
		t.Fatalf("listed %d sessions, want %d", len(all), len(wantOrder))
	}
	for i, id := range wantOrder {
		if all[i].ID != id {
			t.Errorf("session %d = %q, want %q: newest activity first", i, all[i].ID, id)
		}
	}

	// A workspace filter lists only its sessions, in the same order.
	scoped, _, err := store.ListSessions(ctx, workspace.ID, "", 50)
	if err != nil || len(scoped) != 2 || scoped[0].ID != first.ID || scoped[1].ID != second.ID {
		t.Errorf("ListSessions(workspace) = %+v, %v; want first then second", scoped, err)
	}

	// Paging one at a time walks the same order without repeats or skips.
	var walked []string
	cursor := ""
	for range wantOrder {
		page, next, err := store.ListSessions(ctx, "", cursor, 1)
		if err != nil || len(page) != 1 {
			t.Fatalf("ListSessions(cursor %q) = %d items, %v; want one", cursor, len(page), err)
		}
		walked = append(walked, page[0].ID)
		cursor = next
	}
	if cursor != "" {
		t.Errorf("cursor after the last page = %q, want none", cursor)
	}
	if !reflect.DeepEqual(walked, wantOrder) {
		t.Errorf("paged order = %v, want %v", walked, wantOrder)
	}
}
