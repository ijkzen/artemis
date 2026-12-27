package agent

import (
	"context"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// TestCanceledActorBeforeClaimSettlesInterrupted protects the invariant that a
// parent interrupt landing before a freshly started actor reaches its claim
// still leaves a terminal interrupted execution and a paused queue. If the
// pre-flight reads inherit the canceled context they fail as an empty inbox,
// the actor exits without a terminal fact or pause, and the scheduler restarts
// the session with a fresh context, losing the interrupt.
func TestCanceledActorBeforeClaimSettlesInterrupted(t *testing.T) {
	t.Parallel()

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
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "work", Delivery: protocol.InboxDeliveryQueue,
	}, DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}

	runtime := New(store, Options{})
	execCtx, cancel := context.WithCancel(ctx)
	cancel()
	execution := &activeExecution{workspaceID: workspace.ID, cancel: func() {}}
	execution.setReason(protocol.InterruptReasonUser)

	if pause := runtime.execute(execCtx, session.ID, workspace.ID, execution); !pause {
		t.Fatal("execute() pause = false, want the interrupted queue held")
	}
	latest, err := store.LatestExecution(ctx, session.ID)
	if err != nil {
		t.Fatalf("LatestExecution: %v", err)
	}
	if latest.Status != protocol.ExecutionStatusInterrupted || latest.Reason != protocol.InterruptReasonUser {
		t.Fatalf("execution = %+v, want interrupted(user)", latest)
	}
	reloaded, err := store.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if !reloaded.InboxPaused || reloaded.InboxPauseReason != protocol.InboxPauseStopped {
		t.Fatalf("session = %+v, want the inbox paused by the stop", reloaded)
	}
}
