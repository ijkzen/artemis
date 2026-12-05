package state_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// insertWorktree records a ready worktree for the workspace in its own
// temporary directory.
func insertWorktree(t *testing.T, store *state.Store, workspaceID, name string) *state.Worktree {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatalf("create worktree directory: %v", err)
	}
	worktree, err := store.InsertWorktree(context.Background(), state.Worktree{
		WorkspaceID: workspaceID,
		Name:        name,
		Path:        path,
		Branch:      "artemis/" + name,
		State:       state.WorktreeStateReady,
	})
	if err != nil {
		t.Fatalf("InsertWorktree: %v", err)
	}
	return worktree
}

func TestWorktreeRowsRoundTripAndDelete(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	worktree := insertWorktree(t, store, workspace.ID, "feature")

	if !protocol.ValidID(worktree.ID) || worktree.ID[:3] != protocol.PrefixWorktree {
		t.Errorf("ID = %q, want a wt_ prefixed UUIDv7", worktree.ID)
	}
	if worktree.WorkspaceID != workspace.ID || worktree.State != state.WorktreeStateReady {
		t.Errorf("worktree = %+v, want workspace %s ready", *worktree, workspace.ID)
	}
	listed, err := store.ListWorktrees(ctx, workspace.ID)
	if err != nil || len(listed) != 1 || listed[0].ID != worktree.ID {
		t.Fatalf("ListWorktrees = %+v, %v; want the inserted row", listed, err)
	}
	if err := store.UpdateWorktreeState(ctx, worktree.ID, state.WorktreeStateRemoving); err != nil {
		t.Fatalf("UpdateWorktreeState: %v", err)
	}
	removing, err := store.GetWorktree(ctx, worktree.ID)
	if err != nil || removing.State != state.WorktreeStateRemoving || removing.RemovedMs == 0 {
		t.Errorf("worktree = %+v, %v; want removing with a removed timestamp", removing, err)
	}
	if err := store.DeleteWorktreeRow(ctx, worktree.ID); err != nil {
		t.Fatalf("DeleteWorktreeRow: %v", err)
	}
	if _, err := store.GetWorktree(ctx, worktree.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("GetWorktree after delete = %v, want ErrNotFound", err)
	}
}

func TestMoveSessionAppendsMovedEventAndBindsWorktree(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "work")
	worktree := insertWorktree(t, store, workspace.ID, "feature")

	moved, err := store.MoveSession(ctx, session.ID, worktree.ID)
	if err != nil {
		t.Fatalf("MoveSession: %v", err)
	}
	if moved.Directory != worktree.Path {
		t.Errorf("Directory = %q, want the worktree %q", moved.Directory, worktree.Path)
	}

	events := readLog(t, store, session.ID, 0)
	if len(events) != 2 {
		t.Fatalf("log has %d events, want created and moved: %+v", len(events), events)
	}
	moveEvent := events[1]
	if moveEvent.Type != protocol.EventSessionMoved || moveEvent.Seq != 2 {
		t.Errorf("second event = %s seq %d, want session.moved seq 2", moveEvent.Type, moveEvent.Seq)
	}
	decoded, err := protocol.DecodeEventData(moveEvent.Type, moveEvent.Version, moveEvent.Data)
	if err != nil {
		t.Fatalf("decode session.moved: %v", err)
	}
	if got, ok := decoded.(*protocol.SessionMovedData); !ok || got.Directory != worktree.Path {
		t.Errorf("payload = %#v, want the worktree directory", decoded)
	}

	bound, err := store.GetWorktree(ctx, worktree.ID)
	if err != nil || bound.SessionID != session.ID {
		t.Errorf("worktree session = %q, %v; want %q", bound.SessionID, err, session.ID)
	}
}

func TestMoveSessionBackToWorkspaceRootDetachesWorktree(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "work")
	worktree := insertWorktree(t, store, workspace.ID, "feature")
	if _, err := store.MoveSession(ctx, session.ID, worktree.ID); err != nil {
		t.Fatalf("MoveSession into worktree: %v", err)
	}

	back, err := store.MoveSession(ctx, session.ID, "")
	if err != nil {
		t.Fatalf("MoveSession back: %v", err)
	}
	if back.Directory != workspace.Root {
		t.Errorf("Directory = %q, want the workspace root %q", back.Directory, workspace.Root)
	}
	detached, err := store.GetWorktree(ctx, worktree.ID)
	if err != nil || detached.SessionID != "" {
		t.Errorf("worktree session = %q, %v; want detached", detached.SessionID, err)
	}
	// Moving back to where it already is is a no-op, not another event.
	if _, err := store.MoveSession(ctx, session.ID, ""); err != nil {
		t.Fatalf("MoveSession idempotent: %v", err)
	}
	if events := readLog(t, store, session.ID, 0); len(events) != 3 {
		t.Errorf("log has %d events, want created, moved, moved back", len(events))
	}
}

func TestMoveSessionRefusals(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "work")
	worktree := insertWorktree(t, store, workspace.ID, "feature")

	if _, err := store.Append(ctx, session.ID, protocol.EventExecutionStarted, protocol.EventVersion1,
		[]byte(`{"model":"fake"}`)); err != nil {
		t.Fatalf("append execution.started: %v", err)
	}
	if _, err := store.MoveSession(ctx, session.ID, worktree.ID); !errors.Is(err, state.ErrSessionBusy) {
		t.Errorf("MoveSession busy = %v, want ErrSessionBusy", err)
	}
	if _, err := store.Append(ctx, session.ID, protocol.EventExecutionInterrupted, protocol.EventVersion1,
		[]byte(`{"reason":"user"}`)); err != nil {
		t.Fatalf("append execution.interrupted: %v", err)
	}

	other := registerDir(t, store)
	foreign := insertWorktree(t, store, other.ID, "foreign")
	if _, err := store.MoveSession(ctx, session.ID, foreign.ID); !errors.Is(err, state.ErrWorkspaceMismatch) {
		t.Errorf("MoveSession cross workspace = %v, want ErrWorkspaceMismatch", err)
	}

	inUse := insertWorktree(t, store, workspace.ID, "taken")
	holder := createSession(t, store, workspace.ID, "holder")
	if _, err := store.MoveSession(ctx, holder.ID, inUse.ID); err != nil {
		t.Fatalf("MoveSession holder: %v", err)
	}
	if _, err := store.MoveSession(ctx, session.ID, inUse.ID); !errors.Is(err, state.ErrWorktreeInUse) {
		t.Errorf("MoveSession in-use = %v, want ErrWorktreeInUse", err)
	}
}

func TestForkCopiesAMovedSession(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "work")
	worktree := insertWorktree(t, store, workspace.ID, "feature")
	if _, err := store.MoveSession(ctx, session.ID, worktree.ID); err != nil {
		t.Fatalf("MoveSession: %v", err)
	}

	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if fork.Directory != worktree.Path {
		t.Errorf("fork directory = %q, want the moved directory %q", fork.Directory, worktree.Path)
	}
	events := readLog(t, store, fork.ID, 0)
	if len(events) != 2 {
		t.Fatalf("fork log has %d events, want forked and moved: %+v", len(events), events)
	}
	if events[1].Type != protocol.EventSessionMoved {
		t.Errorf("last fork event = %s, want session.moved", events[1].Type)
	}
}

func TestBeginWorktreeRemovalRefusesASessionWorkingInTheDirectory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "source")
	worktree := insertWorktree(t, store, workspace.ID, "feature")
	if _, err := store.MoveSession(ctx, session.ID, worktree.ID); err != nil {
		t.Fatalf("MoveSession: %v", err)
	}
	// A fork inherits the source's directory without claiming the worktree
	// binding; moving the source out clears the binding but the fork still
	// works in the checkout.
	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if fork.Directory != worktree.Path {
		t.Fatalf("fork directory = %q, want %q", fork.Directory, worktree.Path)
	}
	if _, err := store.MoveSession(ctx, session.ID, ""); err != nil {
		t.Fatalf("MoveSession source back: %v", err)
	}
	if _, err := store.BeginWorktreeRemoval(ctx, worktree.ID); !errors.Is(err, state.ErrWorktreeInUse) {
		t.Fatalf("BeginWorktreeRemoval with a fork working there = %v, want ErrWorktreeInUse", err)
	}
	row, err := store.GetWorktree(ctx, worktree.ID)
	if err != nil || row.State != state.WorktreeStateReady {
		t.Errorf("worktree = %+v, %v; want ready after the refused removal", row, err)
	}

	if _, err := store.MoveSession(ctx, fork.ID, ""); err != nil {
		t.Fatalf("MoveSession fork back: %v", err)
	}
	removing, err := store.BeginWorktreeRemoval(ctx, worktree.ID)
	if err != nil {
		t.Fatalf("BeginWorktreeRemoval after the fork left: %v", err)
	}
	if removing.State != state.WorktreeStateRemoving || removing.RemovedMs == 0 {
		t.Errorf("removing = %+v, want removing with a timestamp", *removing)
	}
}

func TestMoveSessionBindsAnUnboundWorktreeDirectory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "source")
	worktree := insertWorktree(t, store, workspace.ID, "feature")
	if _, err := store.MoveSession(ctx, session.ID, worktree.ID); err != nil {
		t.Fatalf("MoveSession source: %v", err)
	}
	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if _, err := store.MoveSession(ctx, session.ID, ""); err != nil {
		t.Fatalf("MoveSession source back: %v", err)
	}
	before := readLog(t, store, fork.ID, 0)

	rebound, err := store.MoveSession(ctx, fork.ID, worktree.ID)
	if err != nil {
		t.Fatalf("MoveSession fork into the same directory: %v", err)
	}
	if rebound.Directory != worktree.Path {
		t.Errorf("directory = %q, want %q", rebound.Directory, worktree.Path)
	}
	row, err := store.GetWorktree(ctx, worktree.ID)
	if err != nil || row.SessionID != fork.ID {
		t.Errorf("worktree session = %q, %v; want the fork %q", row.SessionID, err, fork.ID)
	}
	if after := readLog(t, store, fork.ID, 0); len(after) != len(before) {
		t.Errorf("no-op move appended %d events, want none", len(after)-len(before))
	}
}
