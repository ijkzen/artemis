package state_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Claims and execution.started share one transaction: a failed batch leaves
// neither an event nor a claim, and a failed release batch keeps the claim.
func TestExecutionClaimBatchAtomicity(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	_, err := store.AppendClaimedBatch(ctx, session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
	)
	if err == nil {
		t.Fatal("batch with two open executions succeeded, want unique-index failure")
	}
	if _, err := store.ExecutionClaim(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("claim after rolled-back start = %v, want ErrNotFound", err)
	}
	if open, err := store.OpenExecutions(ctx); err != nil || len(open) != 0 {
		t.Fatalf("open executions after rollback = %+v, %v; want none", open, err)
	}
	events, err := store.ReadEvents(ctx, session.ID, 0, 1_000_000, 100)
	if err != nil || len(events) != 1 {
		t.Fatalf("events after rollback = %d, %v; want only session.created", len(events), err)
	}

	if _, err := store.AppendClaimedBatch(ctx, session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
	); err != nil {
		t.Fatalf("AppendClaimedBatch: %v", err)
	}
	// A release batch whose event projection fails must roll back the release.
	_, err = store.AppendReleasingBatch(ctx, session.ID,
		eventInput(t, protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: "msg_missing"}),
	)
	if !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("release batch with missing inbox item error = %v, want ErrNotFound", err)
	}
	claim, err := store.ExecutionClaim(ctx, session.ID)
	if err != nil || claim.ResumeAttempts != 0 {
		t.Fatalf("claim after rolled-back release = %+v, %v; want still claimed", claim, err)
	}
}

// Claim re-claim is a no-op on claimed_ms and counter, while release resets the
// counter so the next turn's claim starts at zero.
func TestExecutionClaimReleaseResetsResumeCounter(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := store.AppendClaimedBatch(ctx, session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
	); err != nil {
		t.Fatalf("AppendClaimedBatch: %v", err)
	}
	first, err := store.ExecutionClaim(ctx, session.ID)
	if err != nil {
		t.Fatalf("ExecutionClaim: %v", err)
	}
	if _, err := store.CountExecutionResume(ctx, session.ID); err != nil {
		t.Fatalf("CountExecutionResume: %v", err)
	}
	// Re-claiming on an already-claimed session does not reset the counter.
	if _, err := store.AppendClaimedBatch(ctx, session.ID,
		eventInput(t, protocol.EventSessionRenamed, &protocol.SessionRenamedData{Title: "renamed"}),
	); err != nil {
		t.Fatalf("AppendClaimedBatch rename: %v", err)
	}
	beforeClose, err := store.ExecutionClaim(ctx, session.ID)
	if err != nil {
		t.Fatalf("ExecutionClaim before close: %v", err)
	}
	if beforeClose.ClaimedMs != first.ClaimedMs || beforeClose.ResumeAttempts != 1 {
		t.Fatalf("claim after re-claim = %+v, want claimed_ms %d and attempts 1", beforeClose, first.ClaimedMs)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if store.HasExclusiveLock() {
		t.Fatal("HasExclusiveLock true after Close")
	}

	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if !reopened.HasExclusiveLock() {
		t.Fatal("HasExclusiveLock false on reopened store")
	}
	persisted, err := reopened.ExecutionClaim(ctx, session.ID)
	if err != nil || persisted.ResumeAttempts != 1 {
		t.Fatalf("persisted claim = %+v, %v; want ResumeAttempts 1", persisted, err)
	}

	// A non-shutdown user-stop interrupt releases the claim and resets counter.
	if _, err := reopened.AppendReleasingBatch(ctx, session.ID,
		eventInput(t, protocol.EventExecutionInterrupted, &protocol.ExecutionInterruptedData{
			Reason: protocol.InterruptReasonUser,
		}),
	); err != nil {
		t.Fatalf("AppendReleasingBatch interrupt: %v", err)
	}
	if _, err := reopened.ExecutionClaim(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("claim after release = %v, want ErrNotFound", err)
	}
	if _, err := reopened.AppendClaimedBatch(ctx, session.ID,
		eventInput(t, protocol.EventSessionRenamed, &protocol.SessionRenamedData{Title: "second turn"}),
	); err != nil {
		t.Fatalf("AppendClaimedBatch new claim: %v", err)
	}
	fresh, err := reopened.ExecutionClaim(ctx, session.ID)
	if err != nil || fresh.ResumeAttempts != 0 {
		t.Fatalf("new turn claim = %+v, %v; want ResumeAttempts 0", fresh, err)
	}
}

// Root-only listing, child release, and session deletion FK cascade keep claims
// from leaking onto sessions that are deleted or never resumed.
func TestExecutionClaimCleanupAndCascade(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	root := createSession(t, store, workspace.ID, "root")
	child, err := store.CreateChildSession(ctx, root.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	for _, id := range []string{root.ID, child.ID} {
		if _, err := store.AppendClaimedBatch(ctx, id,
			eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		); err != nil {
			t.Fatalf("AppendClaimedBatch %s: %v", id, err)
		}
	}

	claims, err := store.SuspendedRootClaims(ctx)
	if err != nil || len(claims) != 1 || claims[0].SessionID != root.ID {
		t.Fatalf("SuspendedRootClaims = %+v, %v; want only root", claims, err)
	}
	released, err := store.ReleaseChildExecutionClaims(ctx)
	if err != nil || released != 1 {
		t.Fatalf("ReleaseChildExecutionClaims = %d, %v; want 1", released, err)
	}
	if _, err := store.ExecutionClaim(ctx, child.ID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("child claim after release = %v, want ErrNotFound", err)
	}

	// A second root session's claim disappears with the session row via FK
	// cascade when DeleteSession removes the session and its log.
	other := createSession(t, store, workspace.ID, "other")
	if _, err := store.AppendClaimedBatch(ctx, other.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
	); err != nil {
		t.Fatalf("AppendClaimedBatch other: %v", err)
	}
	if err := store.DeleteSession(ctx, other.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := store.ExecutionClaim(ctx, other.ID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("deleted session claim = %v, want ErrNotFound", err)
	}
	var remaining int
	if err := store.Read.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM session_execution_claims WHERE session_id = ?`, other.ID,
	).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("claim rows for deleted session = %d, %v; want 0", remaining, err)
	}

	// Deleting a workspace cascades to its sessions and then their claims.
	if err := store.DeleteWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}
	var total int
	if err := store.Read.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM session_execution_claims`,
	).Scan(&total); err != nil || total != 0 {
		t.Fatalf("claim rows after workspace cascade = %d, %v; want 0", total, err)
	}
}
