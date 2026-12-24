package state_test

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// A move control executes its session.moved event, binding update, location
// notice, and control deletion in one transaction, so a second apply is a no-op
// and never duplicates either event or notice.
func TestSessionMoveControlAppliesAtomicallyOnceAndClearsBinding(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "move me")
	worktree := insertWorktree(t, store, workspace.ID, "bound")
	if _, err := store.MoveSession(ctx, session.ID, worktree.ID); err != nil {
		t.Fatalf("MoveSession into worktree: %v", err)
	}

	target := t.TempDir()
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutSessionMoveControl(ctx, session.ID, resolved, ""); err != nil {
		t.Fatalf("PutSessionMoveControl: %v", err)
	}
	if _, err := store.PutSessionMoveControl(ctx, session.ID, resolved, ""); !errors.Is(err, state.ErrMoveControlConflict) {
		t.Fatalf("duplicate PutSessionMoveControl = %v, want ErrMoveControlConflict", err)
	}
	if !store.HasSessionMoveControl(ctx, session.ID) {
		t.Fatal("HasSessionMoveControl false while control pending")
	}

	moved, applied, err := store.ApplySessionMoveControl(ctx, session.ID, "location notice body")
	if err != nil || !applied {
		t.Fatalf("ApplySessionMoveControl = %+v, %v, %v", moved, applied, err)
	}
	if moved.Directory != resolved {
		t.Fatalf("moved directory = %q, want %q", moved.Directory, resolved)
	}
	bound, err := store.GetWorktree(ctx, worktree.ID)
	if err != nil || bound.SessionID != "" {
		t.Fatalf("worktree binding after plain directory move = %+v (%v), want detached", bound, err)
	}
	if store.HasSessionMoveControl(ctx, session.ID) {
		t.Fatal("control row survived successful apply")
	}

	again, applied, err := store.ApplySessionMoveControl(ctx, session.ID, "location notice body")
	if err != nil || applied {
		t.Fatalf("second ApplySessionMoveControl = %+v, %v, %v; want no-op", again, applied, err)
	}
	events, err := store.ReadEvents(ctx, session.ID, 0, math.MaxInt64, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	movedCount := 0
	for _, ev := range events {
		if ev.Type == protocol.EventSessionMoved {
			movedCount++
		}
	}
	if movedCount != 2 {
		t.Fatalf("session.moved count = %d, want 2 (worktree bind plus one control move)", movedCount)
	}
	messages, err := store.ListMessages(ctx, session.ID)
	if err != nil || len(messages) != 1 || messages[0].Text != "location notice body" {
		t.Fatalf("messages after apply = %+v, %v; want one location notice", messages, err)
	}
}

// MoveSessionDirectory moves an idle session to an arbitrary directory and
// detaches its worktree binding, while refusing a busy session.
func TestMoveSessionDirectoryClearsBindingAndRefusesBusy(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "dir move")
	worktree := insertWorktree(t, store, workspace.ID, "wt")
	if _, err := store.MoveSession(ctx, session.ID, worktree.ID); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	moved, err := store.MoveSessionDirectory(ctx, session.ID, target)
	if err != nil || moved.Directory != target {
		t.Fatalf("MoveSessionDirectory = %+v, %v", moved, err)
	}
	if wt, _ := store.GetWorktree(ctx, worktree.ID); wt.SessionID != "" {
		t.Fatalf("worktree still bound after directory move: %+v", wt)
	}
	if _, err := os.Stat(moved.Directory); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Append(ctx, session.ID, protocol.EventExecutionStarted, protocol.EventVersion1,
		[]byte(`{"model":"fake"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MoveSessionDirectory(ctx, session.ID, target); !errors.Is(err, state.ErrSessionBusy) {
		t.Fatalf("MoveSessionDirectory on busy = %v, want ErrSessionBusy", err)
	}
}
