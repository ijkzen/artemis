package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// gcTestGit runs one git command in dir.
func gcTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// gcTestTreeExists reports whether treeID is still in the directory's snapshot
// object database.
func gcTestTreeExists(t *testing.T, manager *Manager, workspaceID, dir, treeID string) bool {
	t.Helper()
	repo, err := manager.repository(context.Background(), workspaceID, dir)
	if err != nil {
		t.Fatalf("repository: %v", err)
	}
	env, err := manager.shadowEnv(repo, "")
	if err != nil {
		t.Fatalf("shadow env: %v", err)
	}
	_, err = manager.run(context.Background(), repo.worktree, env, nil, "cat-file", "-e", treeID+"^{tree}")
	return err == nil
}

// appendGCTestStep appends one step's start and end events, projecting the two
// snapshot rows with the given tree.
func appendGCTestStep(t *testing.T, store *state.Store, sessionID string, step int64, treeID string) (startID, endID string) {
	t.Helper()
	startID = protocol.NewID(protocol.PrefixSnapshot)
	endID = protocol.NewID(protocol.PrefixSnapshot)
	inputs := []state.EventInput{
		gcTestEvent(t, protocol.EventStepStarted, &protocol.StepStartedData{
			Step: step, MessageID: protocol.NewID(protocol.PrefixMessage),
			SnapshotID: startID, SnapshotTreeID: treeID,
		}),
		gcTestEvent(t, protocol.EventStepEnded, &protocol.StepEndedData{
			Step: step, SnapshotID: endID, SnapshotTreeID: treeID,
		}),
	}
	if _, err := store.AppendBatch(context.Background(), sessionID, inputs...); err != nil {
		t.Fatalf("append step %d: %v", step, err)
	}
	return startID, endID
}

func gcTestEvent(t *testing.T, eventType string, data protocol.EventData) state.EventInput {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("encode %s: %v", eventType, err)
	}
	return state.EventInput{Type: eventType, Version: protocol.EventVersion1, Data: raw}
}

// TestForkInTheRowDeletionWindowKeepsItsSnapshotTree covers the window between
// retention deleting an expired snapshot row and object pruning removing its
// tree. A fork that starts there must see only rows whose trees survive, and
// the trees it copies must stay reachable once pruning runs.
func TestForkInTheRowDeletionWindowKeepsItsSnapshotTree(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := t.TempDir()
	gcTestGit(t, repo, "init", "--quiet")
	writeTracked := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte(content), 0o644); err != nil {
			t.Fatalf("write tracked.txt: %v", err)
		}
	}

	manager, err := New(Options{Dir: t.TempDir(), RetentionSteps: 1, RetentionAge: -1})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, repo)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	writeTracked("old\n")
	oldArtifact, err := manager.Capture(ctx, workspace.ID, repo)
	if err != nil {
		t.Fatalf("Capture old: %v", err)
	}
	oldStart, oldEnd := appendGCTestStep(t, store, session.ID, 1, oldArtifact.TreeID)

	writeTracked("new\n")
	newArtifact, err := manager.Capture(ctx, workspace.ID, repo)
	if err != nil {
		t.Fatalf("Capture new: %v", err)
	}
	newStart, newEnd := appendGCTestStep(t, store, session.ID, 2, newArtifact.TreeID)

	// Phase one deletes the expired rows but does not touch the object
	// database yet: this is exactly the window a concurrent fork can enter.
	read, err := manager.deleteExpiredSnapshots(ctx, store)
	if err != nil {
		t.Fatalf("deleteExpiredSnapshots: %v", err)
	}
	for _, id := range []string{oldStart, oldEnd} {
		if _, err := store.GetSnapshot(ctx, id); !errors.Is(err, state.ErrNotFound) {
			t.Errorf("expired snapshot %s survived row deletion (%v)", id, err)
		}
	}
	for _, id := range []string{newStart, newEnd} {
		if _, err := store.GetSnapshot(ctx, id); err != nil {
			t.Errorf("retained snapshot %s was deleted: %v", id, err)
		}
	}
	if !gcTestTreeExists(t, manager, workspace.ID, repo, oldArtifact.TreeID) {
		t.Fatal("expired tree was pruned before its row was deleted")
	}
	if !gcTestTreeExists(t, manager, workspace.ID, repo, newArtifact.TreeID) {
		t.Fatal("retained tree was pruned")
	}

	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	forkSnapshots, err := store.ListSnapshots(ctx, fork.ID)
	if err != nil || len(forkSnapshots) != 2 {
		t.Fatalf("ListSnapshots(fork) = %d, %v; want the retained step's two snapshots",
			len(forkSnapshots), err)
	}
	for _, snapshot := range forkSnapshots {
		if snapshot.TreeID != newArtifact.TreeID {
			t.Errorf("fork snapshot %s tree = %s, want the retained %s",
				snapshot.ID, snapshot.TreeID, newArtifact.TreeID)
		}
	}

	// Phase two pins every row that still exists, including the fork's copies,
	// then reclaims the expired tree.
	if err := manager.pruneSnapshotObjects(ctx, store, read); err != nil {
		t.Fatalf("pruneSnapshotObjects: %v", err)
	}
	if gcTestTreeExists(t, manager, workspace.ID, repo, oldArtifact.TreeID) {
		t.Error("expired tree survived object pruning")
	}
	if !gcTestTreeExists(t, manager, workspace.ID, repo, newArtifact.TreeID) {
		t.Error("object pruning removed the tree the fork copied")
	}
	after, err := store.ListSnapshots(ctx, fork.ID)
	if err != nil || len(after) != 2 {
		t.Errorf("ListSnapshots(fork) after pruning = %d, %v; want two restorable rows",
			len(after), err)
	}
	for _, snapshot := range after {
		if !gcTestTreeExists(t, manager, workspace.ID, repo, snapshot.TreeID) {
			t.Errorf("fork snapshot %s points at a missing tree %s", snapshot.ID, snapshot.TreeID)
		}
	}
}
