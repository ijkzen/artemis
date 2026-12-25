package agent

import (
	"context"
	"errors"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// applyPendingCompactionControl executes at most one pending manual compaction
// control. Callers invoke it only at safe boundaries: no assistant step is open
// and every started tool has been joined and has a durable terminal fact.
func (r *Runtime) applyPendingCompactionControl(ctx context.Context, sessionID, workspaceID string, execution *activeExecution) (bool, error) {
	control, err := r.store.NextPendingSessionCompactionControl(ctx, sessionID)
	if errors.Is(err, state.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Never cross a pending move control: apply the move at this same safe
	// boundary before choosing the compaction's context and model.
	if _, err := r.applyPendingMove(ctx, sessionID); err != nil {
		return false, err
	}
	target := r.compactionTargetFor(ctx, sessionID, workspaceID, execution)
	_, _, runErr := r.runCompaction(ctx, sessionID, target, protocol.CompactionTriggerManual, control.ID)
	r.signalCompactionWaiters(control.ID)
	if ctx.Err() != nil {
		return true, errInterrupted
	}
	if runErr != nil {
		// Summary failures are already persisted and settle the control failed.
		// Only an unsettled control (a storage failure) is an execution error.
		stored, readErr := r.store.SessionCompactionControl(ctx, control.ID)
		if readErr != nil {
			return true, readErr
		}
		if stored.State == "pending" || stored.State == "running" {
			persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_, failErr := r.store.FailCompaction(persistCtx, sessionID, control.ID, state.CompactionFailInput{
				Agent: CompactionAgentID, Trigger: protocol.CompactionTriggerManual,
				ErrorCode: "compaction.failed", ErrorMessage: "Compaction failed to persist its progress",
			})
			cancel()
			r.signalCompactionWaiters(control.ID)
			if failErr != nil {
				r.log.Error("agent: settle errored compaction control failed", "session", sessionID, "error", failErr)
			}
			return true, nil
		}
		r.log.Warn("agent: manual compaction failed", "session", sessionID, "control", control.ID, "error", runErr)
	}
	return true, nil
}

// recoverPendingCompactionControls wakes idle non-claimed sessions that still
// carry a never-started pending manual control after restart. Running controls
// were already settled failed by Recover and are never woken again.
func (r *Runtime) recoverPendingCompactionControls(ctx context.Context, claimed map[string]bool) {
	controls, err := r.store.ListPendingSessionCompactionControls(ctx)
	if err != nil {
		r.log.Warn("agent: list compaction controls for recovery", "error", err)
		return
	}
	for _, control := range controls {
		if ctx.Err() != nil || !r.Accepting() {
			return
		}
		if claimed[control.SessionID] || r.Active(control.SessionID) {
			continue
		}
		r.Wake(ctx, control.SessionID, childWorkspaceID(ctx, r.store, control.SessionID))
	}
}
