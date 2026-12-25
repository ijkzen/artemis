package state_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
)

// TestWorkspaceModelPersistsSeparatelyFromSessions protects the project
// last-manual pair contract: the pair survives a server restart in SQLite,
// is scoped to one workspace, bumps the revision only on real changes, and
// never rewrites any session's own model.
func TestWorkspaceModelPersistsSeparatelyFromSessions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	rootA := t.TempDir()
	rootB := t.TempDir()
	wsA, err := store.RegisterWorkspace(ctx, rootA)
	if err != nil {
		t.Fatalf("RegisterWorkspace A: %v", err)
	}
	wsB, err := store.RegisterWorkspace(ctx, rootB)
	if err != nil {
		t.Fatalf("RegisterWorkspace B: %v", err)
	}
	sA1, err := store.CreateSession(ctx, wsA.ID, "first")
	if err != nil {
		t.Fatalf("CreateSession A1: %v", err)
	}
	sA2, err := store.CreateSession(ctx, wsA.ID, "second")
	if err != nil {
		t.Fatalf("CreateSession A2: %v", err)
	}
	if _, err := store.SetSessionModel(ctx, sA2.ID, "p/old#high"); err != nil {
		t.Fatalf("SetSessionModel A2: %v", err)
	}

	updated, err := store.SetWorkspaceModel(ctx, wsA.ID, "p/new#low")
	if err != nil {
		t.Fatalf("SetWorkspaceModel: %v", err)
	}
	if updated.Model != "p/new#low" || updated.Revision != wsA.Revision+1 {
		t.Fatalf("updated workspace = %+v, want model p/new#low and revision %d", updated, wsA.Revision+1)
	}

	// An identical write is a no-op and keeps the revision.
	again, err := store.SetWorkspaceModel(ctx, wsA.ID, "p/new#low")
	if err != nil || again.Revision != updated.Revision {
		t.Fatalf("no-op SetWorkspaceModel revision = %+v (%v), want %d", again, err, updated.Revision)
	}

	// Other workspace is untouched, and every session keeps its own model.
	gotB, err := store.GetWorkspace(ctx, wsB.ID)
	if err != nil || gotB.Model != "" {
		t.Errorf("workspace B model = %q (%v), want still empty", gotB.Model, err)
	}
	gotA2, err := store.GetSession(ctx, sA2.ID)
	if err != nil || gotA2.Model != "p/old#high" {
		t.Errorf("session A2 model = %q (%v), want unchanged p/old#high", gotA2.Model, err)
	}
	gotA1, err := store.GetSession(ctx, sA1.ID)
	if err != nil || gotA1.Model != "" {
		t.Errorf("session A1 model = %q (%v), want unchanged empty", gotA1.Model, err)
	}

	// Survives closing and reopening the state directory (restart persistence).
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open reopen: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	persisted, err := reopened.GetWorkspace(ctx, wsA.ID)
	if err != nil || persisted.Model != "p/new#low" {
		t.Fatalf("reopened workspace model = %q (%v), want p/new#low", persisted.Model, err)
	}
	listed, _, err := reopened.ListWorkspaces(ctx, "", 50)
	if err != nil {
		t.Fatalf("ListWorkspaces: %v", err)
	}
	foundListed := false
	for _, row := range listed {
		if row.ID == wsA.ID {
			foundListed = true
			if row.Model != "p/new#low" {
				t.Errorf("ListWorkspaces row model = %q, want p/new#low", row.Model)
			}
		}
	}
	if !foundListed {
		t.Errorf("ListWorkspaces missing workspace A in %+v", listed)
	}

	if _, err := reopened.SetWorkspaceModel(ctx, "ws_missing", "p/x"); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("SetWorkspaceModel unknown workspace error = %v, want ErrNotFound", err)
	}
	cleared, err := reopened.SetWorkspaceModel(ctx, wsA.ID, "")
	if err != nil || cleared.Model != "" {
		t.Errorf("cleared workspace model = %+v (%v), want empty", cleared, err)
	}
}
