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

// The skill listing is the slash menu's skills section: the workspace's
// skill definitions, by ID, the same catalog the skill tool activates
// through.
func TestListWorkspaceSkills(t *testing.T) {
	env := newAgentEnv(t)
	dir := filepath.Join(env.workspace.Root, ".agents", "skills", "review")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}
	body := "---\nname: Review\ndescription: Review the working tree\n---\n\nCheck the diff.\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatalf("write skill: %v", err)
	}

	list, err := env.handler.ListWorkspaceSkills(context.Background(),
		protocol.ListWorkspaceSkillsParams{ID: protocol.ID(env.workspace.ID)})
	if err != nil {
		t.Fatalf("ListWorkspaceSkills: %v", err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("items = %+v, want the one skill", list.Items)
	}
	skill := list.Items[0]
	if skill.ID != "review" {
		t.Errorf("ID = %q, want review", skill.ID)
	}
	if !skill.Name.Set || skill.Name.Value != "Review" {
		t.Errorf("name = %+v, want Review", skill.Name)
	}
	if !skill.Description.Set || skill.Description.Value != "Review the working tree" {
		t.Errorf("description = %+v, want Review the working tree", skill.Description)
	}
}

// A workspace the store does not know is not found.
func TestListWorkspaceSkillsUnknownWorkspace(t *testing.T) {
	env := newAgentEnv(t)
	_, err := env.handler.ListWorkspaceSkills(context.Background(),
		protocol.ListWorkspaceSkillsParams{ID: protocol.ID("ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc")})
	if err == nil {
		t.Fatal("an unknown workspace listed skills")
	}
}

// A handler without the definitions resolver reports the empty catalog
// rather than failing the whole app.
func TestListWorkspaceSkillsWithoutTheResolver(t *testing.T) {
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
	if _, err := handler.ListWorkspaceSkills(context.Background(),
		protocol.ListWorkspaceSkillsParams{ID: protocol.ID(workspace.ID)}); err != nil {
		t.Fatalf("ListWorkspaceSkills: %v", err)
	}
}
