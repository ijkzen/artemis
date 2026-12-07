package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// The command listing is the slash menu's data source: the workspace's
// command definitions, by ID, the same catalog a prompt expands through.
func TestListWorkspaceCommands(t *testing.T) {
	env := newAgentEnv(t)
	dir := filepath.Join(env.workspace.Root, ".artemis", "commands")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir commands: %v", err)
	}
	body := "---\ndescription: Review the diff\n---\n\nReview the working tree.\n"
	if err := os.WriteFile(filepath.Join(dir, "review.md"), []byte(body), 0o644); err != nil {
		t.Fatalf("write command: %v", err)
	}

	list, err := env.handler.ListWorkspaceCommands(context.Background(),
		protocol.ListWorkspaceCommandsParams{ID: protocol.ID(env.workspace.ID)})
	if err != nil {
		t.Fatalf("ListWorkspaceCommands: %v", err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("items = %+v, want the one command", list.Items)
	}
	command := list.Items[0]
	if command.ID != "review" {
		t.Errorf("ID = %q, want review", command.ID)
	}
	if !command.Description.Set || command.Description.Value != "Review the diff" {
		t.Errorf("description = %+v, want Review the diff", command.Description)
	}
}

// A workspace the store does not know is not found.
func TestListWorkspaceCommandsUnknownWorkspace(t *testing.T) {
	env := newAgentEnv(t)
	_, err := env.handler.ListWorkspaceCommands(context.Background(),
		protocol.ListWorkspaceCommandsParams{ID: protocol.ID("ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc")})
	if err == nil {
		t.Fatal("an unknown workspace listed commands")
	}
}

// A handler without the definitions resolver reports the empty catalog
// rather than failing the whole app.
func TestListWorkspaceCommandsWithoutTheResolver(t *testing.T) {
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
	handler := daemon.NewHandler(store, protocol.Meta{}, nil, nil, nil, false)
	if _, err := handler.ListWorkspaceCommands(context.Background(),
		protocol.ListWorkspaceCommandsParams{ID: protocol.ID(workspace.ID)}); err != nil {
		t.Fatalf("ListWorkspaceCommands: %v", err)
	}
}
