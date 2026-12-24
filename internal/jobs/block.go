package jobs

import (
	"context"
	"fmt"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// StartForeground launches a foreground shell process under the manager's
// process-group, log-file, and timeout lifecycle without persisting a
// background notification marker or consuming background active-job slots.
// It can later be converted to background through BackgroundAll.
func (m *Manager) StartForeground(req StartRequest) (*Snapshot, error) {
	return m.start(req, true)
}

// Block waits for one job to finish, to be converted to background, or for ctx
// to be cancelled. When backgrounded is true, the caller must return a running
// acknowledgement immediately: the process keeps running, its foreground
// timeout is disabled, and its completion notification owns delivery. When ctx
// is cancelled while the job is still foreground, Block terminates the process
// group and joins its exit before returning ctx.Err(). A job that converted
// before cancellation is never killed by Block.
func (m *Manager) Block(ctx context.Context, sessionID, jobID string) (snap *Snapshot, backgrounded bool, err error) {
	j := m.lookup(sessionID, jobID)
	if j == nil {
		return nil, false, fmt.Errorf("%w: %s", ErrNotFound, jobID)
	}
	select {
	case <-j.backgrounded:
	case <-j.done:
	case <-ctx.Done():
		j.mu.Lock()
		converted := j.converted
		current := j.snap
		j.mu.Unlock()
		if converted {
			return &current, true, nil
		}
		j.cancel()
		select {
		case <-j.done:
		case <-time.After(10 * time.Second):
		}
		return nil, false, ctx.Err()
	}

	j.mu.Lock()
	converted := j.converted
	current := j.snap
	j.mu.Unlock()
	return &current, converted, nil
}

// BackgroundAll converts every currently running foreground shell job that is
// blocking on sessionID into a durable background job. Each conversion persists
// its running notification marker BEFORE publishing the handoff, disables the
// foreground timeout, and wakes Block waiters; already-background jobs and
// already-converted jobs are left untouched, so an empty session is an
// idempotent no-op.
func (m *Manager) BackgroundAll(sessionID string) ([]Snapshot, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	candidates := append([]*job(nil), m.bySession[sessionID]...)
	m.mu.Unlock()

	out := make([]Snapshot, 0)
	for _, j := range candidates {
		j.mu.Lock()
		if !j.foreground || j.converted || j.snap.Status != StatusRunning {
			j.mu.Unlock()
			continue
		}
		notificationID := j.snap.NotificationID
		if notificationID == "" {
			notificationID = protocol.NewID(protocol.PrefixMessage)
		}
		if m.bgStore != nil {
			now := time.Now().UnixMilli()
			pctx, pcancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := m.bgStore.PutBackgroundNotification(pctx, state.BackgroundNotification{
				NotificationID: notificationID,
				JobID:          j.id,
				Kind:           state.BackgroundKindShell,
				SessionID:      j.session,
				Command:        j.snap.Command,
				Status:         state.BackgroundStatusRunning,
				CreatedMs:      now,
				UpdatedMs:      now,
			})
			pcancel()
			if err != nil {
				j.mu.Unlock()
				return out, fmt.Errorf("jobs: persist handoff marker for %s: %w", j.id, err)
			}
		}
		j.snap.NotificationID = notificationID
		j.converted = true
		j.timeoutDisabled = true
		if j.timer != nil {
			j.timer.Stop()
			j.timer = nil
		}
		snapshot := j.snap
		j.mu.Unlock()

		close(j.backgrounded)
		m.onUpdate(snapshot)
		out = append(out, snapshot)
	}
	return out, nil
}
