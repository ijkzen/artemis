package state_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
)

func TestSavedRulesPersistAndCascade(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}

	created, err := store.CreateSavedRules(ctx, workspace.ID, []state.NewSavedRule{
		{Action: "read", Resource: "/w/.env"},
		{Action: "read", Resource: "/w/secret.txt"},
		{Action: "external_directory", Resource: "/other/*"},
	})
	if err != nil {
		t.Fatalf("CreateSavedRules: %v", err)
	}
	if len(created) != 3 {
		t.Fatalf("created = %+v", created)
	}
	for _, rule := range created {
		if rule.WorkspaceID != workspace.ID || rule.CreatedMs == 0 {
			t.Errorf("rule = %+v", rule)
		}
	}

	// Repeating a create is idempotent and returns the stored row.
	again, err := store.CreateSavedRules(ctx, workspace.ID, []state.NewSavedRule{
		{Action: "read", Resource: "/w/.env"},
	})
	if err != nil {
		t.Fatalf("repeat CreateSavedRules: %v", err)
	}
	if len(again) != 1 || again[0].ID != created[0].ID {
		t.Errorf("repeat created = %+v, want the stored %s", again, created[0].ID)
	}

	updated, err := store.UpdateSavedRule(ctx, created[0].ID, "/w/.env.local")
	if err != nil {
		t.Fatalf("UpdateSavedRule: %v", err)
	}
	if updated.Resource != "/w/.env.local" {
		t.Errorf("updated = %+v", updated)
	}
	if _, err := store.UpdateSavedRule(ctx, created[0].ID, "/w/secret.txt"); !errors.Is(err, state.ErrSavedRuleExists) {
		t.Errorf("conflicting update = %v, want ErrSavedRuleExists", err)
	}

	rules, err := store.ListSavedRules(ctx, workspace.ID)
	if err != nil || len(rules) != 3 {
		t.Fatalf("ListSavedRules = %+v, %v", rules, err)
	}

	// Reopen the same directory: saved rules are durable.
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	persisted, err := reopened.ListSavedRules(ctx, workspace.ID)
	if err != nil || len(persisted) != 3 {
		t.Fatalf("persisted rules = %+v, %v", persisted, err)
	}

	// Deleting the workspace cascades over its saved rules.
	if err := reopened.DeleteWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}
	remaining, err := reopened.ListSavedRules(ctx, workspace.ID)
	if err != nil || len(remaining) != 0 {
		t.Errorf("rules after workspace delete = %+v, %v", remaining, err)
	}
}
