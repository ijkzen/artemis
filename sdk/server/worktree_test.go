package server_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/sdk"
)

func TestWorktreeLifecycleThroughTheSDK(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	workspace, err := client.CreateWorkspace(ctx, gitWorkspace(t))
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	refs, err := client.WorktreeRefs(ctx, workspace.ID)
	if err != nil || !refs.IsGit {
		t.Fatalf("WorktreeRefs = %+v, %v; want isGit=true", refs, err)
	}

	created, err := client.CreateWorktree(ctx, sdk.CreateWorktreeRequest{
		WorkspaceID: workspace.ID,
	})
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	if created.Branch != "" || created.State != "ready" || len(created.Name) != 4 {
		t.Errorf("worktree = %+v, want ready detached with a 4-hex slug", *created)
	}
	list, err := client.ListWorktrees(ctx, workspace.ID)
	if err != nil || len(list.Items) != 1 || list.Items[0].ID != created.ID {
		t.Fatalf("ListWorktrees = %+v, %v; want the created worktree", list, err)
	}

	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{
		WorkspaceID: workspace.ID,
		Title:       "worktree work",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	moved, err := client.MoveSessionTo(ctx, session.ID, sdk.MoveSessionRequest{WorktreeID: created.ID})
	if err != nil || moved.Directory != created.Path {
		t.Fatalf("MoveSessionTo worktree = %+v, %v; want the worktree directory", moved, err)
	}
	if err := client.DeleteWorktree(ctx, created.ID, false); err == nil {
		t.Error("DeleteWorktree on a bound worktree succeeded")
	} else {
		wantAPIError(t, err, http.StatusConflict, "worktree_in_use")
	}

	back, err := client.MoveSessionTo(ctx, session.ID, sdk.MoveSessionRequest{})
	if err != nil || back.Directory != workspace.Root {
		t.Fatalf("MoveSessionTo root = %+v, %v; want workspace root", back, err)
	}
	if err := os.WriteFile(filepath.Join(created.Path, "tracked.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatalf("dirty the worktree: %v", err)
	}
	if err := client.DeleteWorktree(ctx, created.ID, false); err == nil {
		t.Error("DeleteWorktree on a dirty worktree succeeded")
	} else {
		wantAPIError(t, err, http.StatusConflict, "worktree_dirty")
	}
	if err := client.DeleteWorktree(ctx, created.ID, true); err != nil {
		t.Errorf("DeleteWorktree with force: %v", err)
	}
}
