package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/internal/state"
)

// applyPendingMove applies sessionID's durable move control when one is still
// pending, and reports whether a control was consumed. The store commits
// session.moved, the worktree binding update, the location notice message, and
// the control-row deletion in one transaction, so applying it at a Step
// boundary (after step.ended and before the next step's context, snapshot, and
// provider request) cannot race tool side effects and cannot repeat after a
// crash. On failure the control row is dropped so a permanently broken target
// cannot loop the scheduler, and the error is returned to the caller.
func (r *Runtime) applyPendingMove(ctx context.Context, sessionID string) (bool, error) {
	if !r.store.HasSessionMoveControl(ctx, sessionID) {
		return false, nil
	}
	control, err := r.store.SessionMoveControl(ctx, sessionID)
	if errors.Is(err, state.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	oldDir := session.Directory
	targetDir := control.Directory
	notice := fmt.Sprintf("The session working directory changed from %s to %s. Use %s as the current directory for subsequent file, search, and shell operations.", oldDir, targetDir, targetDir)
	moved, applied, err := r.store.ApplySessionMoveControl(ctx, sessionID, notice)
	if err != nil {
		delCtx, cancel := persistContext(context.Background())
		_ = r.store.DeleteSessionMoveControl(delCtx, sessionID)
		cancel()
		return false, err
	}
	if applied {
		if r.opts.CloseSessionTransport != nil {
			r.opts.CloseSessionTransport(sessionID)
		}
		if moved != nil {
			targetDir = moved.Directory
		}
		r.log.Info("agent: session moved at safe boundary", "session", sessionID, "from", oldDir, "to", targetDir)
	}
	return applied, nil
}

// CloseSessionTransportForMove closes a session's model transport hook after an
// immediate idle move, mirroring the hook applied at active move boundaries.
func (r *Runtime) CloseSessionTransportForMove(sessionID string) {
	if r.opts.CloseSessionTransport != nil {
		r.opts.CloseSessionTransport(sessionID)
	}
}

// recoverPendingMoves wakes idle non-claimed sessions that still carry a
// durable move control after restart. Sessions with surviving root claims are
// already resumed by the claim loop (which applies the control before its first
// Step), and active sessions apply it at their next Step boundary.
func (r *Runtime) recoverPendingMoves(ctx context.Context, claimed map[string]bool) {
	controls, err := r.store.ListSessionMoveControls(ctx)
	if err != nil {
		r.log.Warn("agent: list move controls for recovery", "error", err)
		return
	}
	for _, control := range controls {
		if ctx.Err() != nil || !r.Accepting() {
			return
		}
		if claimed[control.SessionID] || r.Active(control.SessionID) {
			continue
		}
		workspaceID := childWorkspaceID(ctx, r.store, control.SessionID)
		r.Wake(ctx, control.SessionID, workspaceID)
	}
}
