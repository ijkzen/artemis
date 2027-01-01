package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/worktree"
	"github.com/ijkzen/artemis/protocol"
)

// worktreeHandler builds a handler over one store with a real Git worktree
// manager.
func worktreeHandler(t *testing.T, root string) (*daemon.Handler, *state.Store, *state.Workspace) {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, root)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	manager, err := worktree.New(worktree.Options{
		Store: store,
		Dir:   filepath.Join(t.TempDir(), "worktrees"),
	})
	if err != nil {
		t.Fatalf("worktree.New: %v", err)
	}
	handler := daemon.NewHandler(store, protocol.Meta{}, nil, nil, nil, false, daemon.WithWorktrees(manager))
	return handler, store, workspace
}

func TestWorktreeHandlersCreateListAndMove(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	handler, store, workspace := worktreeHandler(t, gitRepo(t))
	session, err := store.CreateSession(ctx, workspace.ID, "work")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	created, err := handler.CreateWorktree(ctx, &protocol.CreateWorktreeRequest{
		WorkspaceID: protocol.ID(workspace.ID),
		Name:        protocol.NewOptString("feature"),
	})
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	if created.State != protocol.WorktreeStateReady || created.Branch != "" {
		t.Errorf("worktree = %+v, want ready detached (branch empty)", *created)
	}
	if created.SessionID.Set {
		t.Errorf("new worktree session = %v, want none", created.SessionID)
	}

	list, err := handler.ListWorktrees(ctx, protocol.ListWorktreesParams{
		WorkspaceID: protocol.NewOptID(protocol.ID(workspace.ID)),
	})
	if err != nil {
		t.Fatalf("ListWorktrees: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].ID != created.ID {
		t.Errorf("list = %+v, want the created worktree", list.Items)
	}

	moved, err := handler.MoveSession(ctx,
		&protocol.MoveSessionRequest{WorktreeID: protocol.NewOptID(created.ID)},
		protocol.MoveSessionParams{ID: protocol.ID(session.ID)})
	if err != nil {
		t.Fatalf("MoveSession: %v", err)
	}
	if moved.Directory != created.Path {
		t.Errorf("moved directory = %q, want %q", moved.Directory, created.Path)
	}

	back, err := handler.MoveSession(ctx, &protocol.MoveSessionRequest{},
		protocol.MoveSessionParams{ID: protocol.ID(session.ID)})
	if err != nil {
		t.Fatalf("MoveSession back: %v", err)
	}
	if back.Directory != workspace.Root {
		t.Errorf("directory = %q, want the workspace root %q", back.Directory, workspace.Root)
	}
}

func TestWorktreeHandlersMapTheirRefusals(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	handler, store, workspace := worktreeHandler(t, gitRepo(t))
	plain, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace plain: %v", err)
	}
	_, err = handler.CreateWorktree(ctx, &protocol.CreateWorktreeRequest{
		WorkspaceID: protocol.ID(plain.ID), Name: protocol.NewOptString("feature"),
	})
	wantAPICode(t, err, http.StatusConflict, "unsupported")

	_, err = handler.CreateWorktree(ctx, &protocol.CreateWorktreeRequest{
		WorkspaceID: protocol.ID(workspace.ID), Name: protocol.NewOptString("../escape"),
	})
	wantAPICode(t, err, http.StatusBadRequest, "invalid_name")

	created, err := handler.CreateWorktree(ctx, &protocol.CreateWorktreeRequest{
		WorkspaceID: protocol.ID(workspace.ID), Name: protocol.NewOptString("feature"),
	})
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "work")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := store.Append(ctx, session.ID, protocol.EventExecutionStarted, protocol.EventVersion1,
		[]byte(`{"model":"fake"}`)); err != nil {
		t.Fatalf("append execution.started: %v", err)
	}
	_, err = handler.MoveSession(ctx,
		&protocol.MoveSessionRequest{WorktreeID: protocol.NewOptID(created.ID)},
		protocol.MoveSessionParams{ID: protocol.ID(session.ID)})
	wantAPICode(t, err, http.StatusConflict, "busy")

	if err := os.WriteFile(filepath.Join(created.Path, "tracked.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatalf("dirty the worktree: %v", err)
	}
	err = handler.DeleteWorktree(ctx, protocol.DeleteWorktreeParams{ID: created.ID})
	wantAPICode(t, err, http.StatusConflict, "worktree_dirty")
	if err := handler.DeleteWorktree(ctx, protocol.DeleteWorktreeParams{
		ID: created.ID, Force: protocol.NewOptBool(true),
	}); err != nil {
		t.Errorf("DeleteWorktree with force: %v", err)
	}

	err = handler.DeleteWorktree(ctx, protocol.DeleteWorktreeParams{ID: created.ID})
	wantAPICode(t, err, http.StatusNotFound, "worktree_not_found")
}

// doJSONBody sends one JSON request and returns the response and body.
func doJSONBody(t *testing.T, client *http.Client, method, url, token string, body any) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	_ = resp.Body.Close()
	return resp, raw
}

func TestWorktreeEndpointsOverHTTP(t *testing.T) {
	t.Parallel()

	srv := startTestServer(t, daemon.Options{StateDir: t.TempDir(), Listen: "127.0.0.1:0"})
	client := testClient(t)
	token := srv.LocalToken()
	base := srv.Endpoint()

	resp, body := doJSONBody(t, client, http.MethodPost, base+"/api/v1/workspaces", token,
		map[string]any{"root": gitRepo(t)})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create workspace = %d: %s", resp.StatusCode, body)
	}
	var workspace protocol.Workspace
	if err := json.Unmarshal(body, &workspace); err != nil {
		t.Fatalf("decode workspace: %v", err)
	}

	resp, body = doJSONBody(t, client, http.MethodPost, base+"/api/v1/worktrees", token,
		map[string]any{"workspaceID": workspace.ID, "name": "feature"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create worktree = %d: %s", resp.StatusCode, body)
	}
	var created protocol.Worktree
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("decode worktree: %v", err)
	}

	resp, body = doJSONBody(t, client, http.MethodPost, base+"/api/v1/sessions", token,
		map[string]any{"workspaceID": workspace.ID})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session = %d: %s", resp.StatusCode, body)
	}
	var session protocol.Session
	if err := json.Unmarshal(body, &session); err != nil {
		t.Fatalf("decode session: %v", err)
	}

	resp, body = doJSONBody(t, client, http.MethodPost,
		base+"/api/v1/sessions/"+string(session.ID)+"/move", token,
		map[string]any{"worktreeID": created.ID})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("move session = %d: %s", resp.StatusCode, body)
	}
	var moved protocol.Session
	if err := json.Unmarshal(body, &moved); err != nil {
		t.Fatalf("decode moved session: %v", err)
	}
	if moved.Directory != created.Path {
		t.Errorf("moved directory = %q, want %q", moved.Directory, created.Path)
	}

	resp, body = doJSONBody(t, client, http.MethodDelete,
		base+"/api/v1/worktrees/"+string(created.ID), token, nil)
	if resp.StatusCode != http.StatusConflict || decodeErrorCode(t, body) != "worktree_in_use" {
		t.Fatalf("delete in-use worktree = %d %s, want 409 worktree_in_use", resp.StatusCode, body)
	}
	// Move out, then delete the clean checkout.
	resp, body = doJSONBody(t, client, http.MethodPost,
		base+"/api/v1/sessions/"+string(session.ID)+"/move", token, map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("move session back = %d: %s", resp.StatusCode, body)
	}
	resp, body = doJSONBody(t, client, http.MethodDelete,
		base+"/api/v1/worktrees/"+string(created.ID), token, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete worktree = %d: %s", resp.StatusCode, body)
	}
}

func TestStartReconcilesWorktrees(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stateDir := t.TempDir()
	repo := gitRepo(t)
	store, err := state.Open(ctx, stateDir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	workspace, err := store.RegisterWorkspace(ctx, repo)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	manager, err := worktree.New(worktree.Options{Store: store, Dir: filepath.Join(stateDir, "worktrees")})
	if err != nil {
		t.Fatalf("worktree.New: %v", err)
	}
	created, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Name: "feature"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Simulate a checkout removed while the server was down.
	if err := os.RemoveAll(created.Path); err != nil {
		t.Fatalf("remove worktree directory: %v", err)
	}

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	srv, err := daemon.Start(ctx, daemon.Options{
		StateDir:           stateDir,
		Listen:             "127.0.0.1:0",
		ConfigHome:         t.TempDir(),
		Home:               t.TempDir(),
		DisableConfigWatch: true,
		Logger:             logger,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	// Startup metadata self-clean removes the dead worktree DB row without
	// touching user files or workspace roots; HTTP listing is now empty.
	resp, body := doJSONBody(t, testClient(t), http.MethodGet,
		srv.Endpoint()+"/api/v1/worktrees?workspaceID="+string(workspace.ID), srv.LocalToken(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list worktrees = %d: %s", resp.StatusCode, body)
	}
	var list protocol.WorktreeList
	if err := json.Unmarshal(body, &list); err != nil || len(list.Items) != 0 {
		t.Errorf("startup stale metadata cleanup left worktrees = %+v, %v; logs:\n%s", list, err, logs.String())
	}
}

func TestCreateWorktreeMapsARootInsideTheWorkspace(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	repo := gitRepo(t)
	workspace, err := store.RegisterWorkspace(ctx, repo)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	manager, err := worktree.New(worktree.Options{
		Store: store,
		Dir:   filepath.Join(workspace.Root, ".state", "worktrees"),
	})
	if err != nil {
		t.Fatalf("worktree.New: %v", err)
	}
	handler := daemon.NewHandler(store, protocol.Meta{}, nil, nil, nil, false, daemon.WithWorktrees(manager))
	_, err = handler.CreateWorktree(ctx, &protocol.CreateWorktreeRequest{
		WorkspaceID: protocol.ID(workspace.ID), Name: protocol.NewOptString("feature"),
	})
	wantAPICode(t, err, http.StatusConflict, "worktree_root_inside_workspace")
}
