package state_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func TestCreateChildSessionRecordsParentDepthAndAgent(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	root := createSession(t, store, workspace.ID, "root")

	child, err := store.CreateChildSession(ctx, root.ID, "explore the repo", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	if child.ParentID != root.ID || child.Depth != 1 {
		t.Errorf("child = parent %q depth %d, want parent %q depth 1", child.ParentID, child.Depth, root.ID)
	}
	if child.WorkspaceID != root.WorkspaceID || child.Directory != root.Directory {
		t.Errorf("child = workspace %q directory %q, want the parent's", child.WorkspaceID, child.Directory)
	}
	if child.AgentID != protocol.DefaultAgentID {
		t.Errorf("agent = %q, want the inherited %q", child.AgentID, protocol.DefaultAgentID)
	}
	if child.Title != "explore the repo" || child.Status != state.StatusIdle {
		t.Errorf("child = %q/%q, want the description and idle", child.Title, child.Status)
	}

	grandchild, err := store.CreateChildSession(ctx, child.ID, "nested", "explore")
	if err != nil {
		t.Fatalf("CreateChildSession grandchild: %v", err)
	}
	if grandchild.Depth != 2 || grandchild.AgentID != "explore" {
		t.Errorf("grandchild = depth %d agent %q, want depth 2 and the explicit agent", grandchild.Depth, grandchild.AgentID)
	}

	got, err := store.DescendantSessionIDs(ctx, root.ID)
	if err != nil {
		t.Fatalf("DescendantSessionIDs: %v", err)
	}
	want := []string{grandchild.ID, child.ID}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("descendants = %v, want deepest first %v", got, want)
	}
	if ids, err := store.DescendantSessionIDs(ctx, grandchild.ID); err != nil || len(ids) != 0 {
		t.Errorf("leaf descendants = %v (%v), want none", ids, err)
	}
}

func TestActiveChildCountCountsRunningOrQueuedChildren(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	root := createSession(t, store, workspace.ID, "root")
	child, err := store.CreateChildSession(ctx, root.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}

	if count, err := store.ActiveChildCount(ctx, root.ID); err != nil || count != 0 {
		t.Fatalf("active children = %d (%v), want 0 for a fresh child", count, err)
	}

	_, item, err := store.AdmitPrompt(ctx, child.ID,
		state.Prompt{Text: "work", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	if count, err := store.ActiveChildCount(ctx, root.ID); err != nil || count != 1 {
		t.Fatalf("active children = %d (%v), want 1 for a queued child", count, err)
	}

	// Close the turn exactly as the runtime does, then the child no longer
	// counts against the fan-out limit.
	started, err := store.AppendBatch(ctx, child.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: "x"}),
		eventInput(t, protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: item.ID}),
		eventInput(t, protocol.EventExecutionSucceeded, &protocol.ExecutionSucceededData{}),
	)
	if err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}
	if started[0].SessionID != child.ID {
		t.Fatalf("execution event session = %q, want %q", started[0].SessionID, child.ID)
	}
	if count, err := store.ActiveChildCount(ctx, root.ID); err != nil || count != 0 {
		t.Fatalf("active children = %d (%v), want 0 after the child completed", count, err)
	}
}

func TestDeleteSessionCascadesOverTheSubtree(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	root := createSession(t, store, workspace.ID, "root")
	child, err := store.CreateChildSession(ctx, root.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	grandchild, err := store.CreateChildSession(ctx, child.ID, "grandchild", "")
	if err != nil {
		t.Fatalf("CreateChildSession grandchild: %v", err)
	}

	if err := store.DeleteSession(ctx, root.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	for _, id := range []string{child.ID, grandchild.ID} {
		if _, err := store.GetSession(ctx, id); !errors.Is(err, state.ErrNotFound) {
			t.Errorf("GetSession(%s) = %v, want ErrNotFound after the parent delete", id, err)
		}
	}
	sessions, _, err := store.ListSessions(ctx, workspace.ID, "", 10)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Errorf("sessions = %+v, want the whole tree gone", sessions)
	}
}

func TestDeleteWorkspaceDeletesChildSessionsBeforeParents(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	root := createSession(t, store, workspace.ID, "root")
	if _, err := store.CreateChildSession(ctx, root.ID, "child", ""); err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}

	// A parent-first delete would cascade the child away and then fail to
	// sequence the child's own session.deleted event.
	if err := store.DeleteWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}
	if _, err := store.GetWorkspace(ctx, workspace.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("GetWorkspace = %v, want ErrNotFound", err)
	}
}

// TestSubagentActivityIsDurableAcrossRestart protects the persisted side of
// the activity capsule: direct children and their latest executions come back
// from the store after a restart, a real user prompt hides ended children
// from the previous batch, and a child ending after the prompt stays visible.
func TestSubagentActivityIsDurableAcrossRestart(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store := openStore(t, dir)
	workspace := registerDir(t, store)
	root := createSession(t, store, workspace.ID, "root")

	ended, err := store.CreateChildSession(ctx, root.ID, "ended child", "")
	if err != nil {
		t.Fatalf("CreateChildSession ended: %v", err)
	}
	if _, err := store.AppendBatch(ctx, ended.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventExecutionSucceeded, &protocol.ExecutionSucceededData{}),
	); err != nil {
		t.Fatalf("append ended child execution: %v", err)
	}
	running, err := store.CreateChildSession(ctx, root.ID, "running child", "")
	if err != nil {
		t.Fatalf("CreateChildSession running: %v", err)
	}
	if _, err := store.AppendBatch(ctx, running.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
	); err != nil {
		t.Fatalf("append running child execution: %v", err)
	}

	rows, err := store.SubagentActivity(ctx, root.ID)
	if err != nil {
		t.Fatalf("SubagentActivity: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want the running and ended children", rows)
	}
	byID := map[string]state.SubagentActivity{}
	for _, row := range rows {
		byID[row.ChildSessionID] = row
	}
	if row := byID[running.ID]; row.Status != "running" || row.Title != "running child" || row.EndedMs != 0 {
		t.Errorf("running row = %+v", row)
	}
	if row := byID[ended.ID]; row.Status != "completed" || row.Title != "ended child" || row.EndedMs == 0 {
		t.Errorf("ended row = %+v", row)
	}

	// A real user prompt closes the ended child's batch; the running child
	// stays. The prompt's timestamp must land after the ended execution.
	time.Sleep(3 * time.Millisecond)
	admitPrompt(t, store, root.ID, "", "next task", protocol.InboxDeliveryQueue)
	rows, err = store.SubagentActivity(ctx, root.ID)
	if err != nil {
		t.Fatalf("SubagentActivity after prompt: %v", err)
	}
	if len(rows) != 1 || rows[0].ChildSessionID != running.ID || rows[0].Status != "running" {
		t.Fatalf("rows after prompt = %+v, want only the running child", rows)
	}

	// The running child finishes after the prompt: its result joins the new
	// batch, and the old ended child stays hidden after a store restart.
	time.Sleep(3 * time.Millisecond)
	if _, err := store.AppendBatch(ctx, running.ID,
		eventInput(t, protocol.EventExecutionFailed, &protocol.ExecutionFailedData{Code: "boom", Message: "failed"}),
	); err != nil {
		t.Fatalf("append child failure: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	restarted := openStore(t, dir)
	rows, err = restarted.SubagentActivity(ctx, root.ID)
	if err != nil {
		t.Fatalf("SubagentActivity after restart: %v", err)
	}
	if len(rows) != 1 || rows[0].ChildSessionID != running.ID || rows[0].Status != "failed" || rows[0].EndedMs == 0 {
		t.Fatalf("rows after restart = %+v, want the failed child of the new batch", rows)
	}
}
