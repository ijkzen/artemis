package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

const (
	subagentNoText         = "Subagent completed without a text response."
	subagentFailedText     = "Subagent failed"
	subagentCancelText     = "Subagent cancelled"
	maxBackgroundErrorText = 512
)

// stringSet is a concurrency-safe set consulted by background completion
// watchers. It holds the startup's suspended sessions (suspended root claims
// plus running recoverable background child sessions) so an early background
// completion admitted during recovery never wakes a session that claim or
// subagent recovery is about to resume. It is cleared once startup recovery's
// background pass finishes, after which completions wake parents normally.
type stringSet struct {
	mu    sync.Mutex
	items map[string]bool
}

func newStringSet() *stringSet {
	return &stringSet{items: make(map[string]bool)}
}

func (s *stringSet) add(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	s.items[id] = true
	s.mu.Unlock()
}

func (s *stringSet) has(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.items[id]
}

func (s *stringSet) clear() {
	s.mu.Lock()
	s.items = make(map[string]bool)
	s.mu.Unlock()
}

// recoverBackground replays durable background notification markers left by
// the previous process before ResumeSuspended resumes root claims. Shell
// notifications are admitted before subagent notifications, and subagent
// recoveries are scheduled before root turns can start, so an interrupted
// parent never starts ahead of its children's outcomes.
func (r *Runtime) recoverBackground(ctx context.Context) error {
	pending, err := r.store.ListBackgroundNotifications(ctx)
	if err != nil {
		return err
	}

	// Keep only child claims that back a running recoverable subagent job; any
	// other orphaned child claim is released (also covers callers that invoke
	// ResumeSuspended without Recover).
	recoverableChildren, err := r.store.RecoverableBackgroundChildIDs(ctx)
	if err != nil {
		return err
	}
	if _, err := r.store.ReleaseChildExecutionClaims(ctx, recoverableChildren...); err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}

	suspended := newStringSet()
	rootClaims, err := r.store.SuspendedRootClaims(ctx)
	if err != nil {
		return err
	}
	for _, claim := range rootClaims {
		if !r.Active(claim.SessionID) {
			suspended.add(claim.SessionID)
		}
	}
	for _, rec := range pending {
		if rec.Kind == state.BackgroundKindSubagent && rec.Status == state.BackgroundStatusRunning &&
			!r.Active(rec.ChildID) {
			suspended.add(rec.ChildID)
		}
	}

	// Shell outcomes first: no model request from a recovered child may start
	// before the shell notices are durable.
	for _, rec := range pending {
		if ctx.Err() != nil {
			suspended.clear()
			return ctx.Err()
		}
		if !r.Accepting() {
			suspended.clear()
			return nil
		}
		if rec.Kind != state.BackgroundKindShell {
			continue
		}
		r.recoverShellNotification(ctx, rec)
	}

	// Then subagents (completed notices plus resumable running children).
	for _, rec := range pending {
		if ctx.Err() != nil {
			suspended.clear()
			return ctx.Err()
		}
		if !r.Accepting() {
			suspended.clear()
			return nil
		}
		if rec.Kind != state.BackgroundKindSubagent {
			continue
		}
		r.recoverSubagentNotification(ctx, rec, suspended)
	}
	// Later asynchronous completions wake parents normally.
	suspended.clear()
	return nil
}

// recoverShellNotification admits one persisted shell outcome with
// resume:false semantics — it writes the durable inbox item but never calls
// Wake, so a long-lived shell notice cannot revive an idle parent. A parent
// interrupted by the restart resumes through its own root execution claim
// after background recovery. A running process is never revived: a marker
// still running at boot is reported as cancelled/server-restarted.
func (r *Runtime) recoverShellNotification(ctx context.Context, rec state.BackgroundNotification) {
	status := rec.Status
	output, errText := rec.Output, rec.Error
	if status == state.BackgroundStatusRunning {
		status = state.BackgroundStatusCancelled
		output = jobs.RestartCancelledShellText
		errText = ""
	}
	text := jobs.NotificationText(rec.JobID, rec.Command, status, output, errText)
	_, _, err := r.store.AdmitBackgroundNotification(ctx, rec.SessionID, rec.NotificationID, text,
		protocol.InboxDeliverySteer, state.InboxSource{Type: "job", ID: rec.JobID}, r.opts.InboxLimit,
		state.WithMessageNotice(protocol.MessageNoticeJobNotification, rec.Command,
			protocol.BackgroundJobNoticeMetadata{JobID: rec.JobID, Status: string(status)}))
	switch {
	case err == nil:
		r.log.Info("agent: delivered recovered shell notification", "job", rec.JobID, "session", rec.SessionID)
	case errors.Is(err, state.ErrNotFound):
		// Target session is gone; drop any leftover marker.
		r.dropBackgroundMarker(rec.NotificationID)
	default:
		r.log.Warn("agent: deliver recovered shell notification", "job", rec.JobID, "error", err)
	}
}

// recoverSubagentNotification replays one persisted background subagent
// marker without re-executing a finished child and without delivering to a
// wrong or deleted session.
func (r *Runtime) recoverSubagentNotification(ctx context.Context, rec state.BackgroundNotification, suspended *stringSet) {
	if rec.ChildID == "" || rec.ParentID == "" {
		_ = r.store.DeleteBackgroundNotification(ctx, rec.NotificationID)
		return
	}
	child, err := r.store.GetSession(ctx, rec.ChildID)
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			_ = r.store.DeleteBackgroundNotification(ctx, rec.NotificationID)
		}
		return
	}
	if _, err := r.store.GetSession(ctx, rec.ParentID); err != nil || child.ParentID != rec.ParentID {
		// Parent deleted or marker does not describe this child: clean the
		// marker and drop any orphaned child claim instead of notifying the
		// wrong session or running an unowned child.
		_ = r.store.DeleteBackgroundNotification(ctx, rec.NotificationID)
		if relErr := r.store.ReleaseExecutionClaim(ctx, rec.ChildID); relErr != nil && !errors.Is(relErr, state.ErrNotFound) {
			r.log.Warn("agent: release unowned background child claim", "session", rec.ChildID, "error", relErr)
		}
		return
	}

	if rec.Status != state.BackgroundStatusRunning {
		// Completed/errored/cancelled before restart (or before a crash that
		// interrupted delivery): admit persisted result once, never re-run.
		r.finishRecoveredSubagent(ctx, rec, rec.Status, rec.Output, rec.Error, suspended)
		return
	}

	_, err = r.store.ExecutionClaim(ctx, rec.ChildID)
	if errors.Is(err, state.ErrNotFound) {
		r.recoverUnclaimedBackgroundChild(ctx, child, rec, suspended)
		return
	}
	if err != nil {
		r.log.Warn("agent: read background child claim", "session", rec.ChildID, "error", err)
		return
	}

	if r.Active(rec.ChildID) || r.store.InboxPaused(ctx, rec.ChildID) {
		// Already owned locally or queue paused: keep claim and marker.
		return
	}

	opCtx, cancel := persistContext(ctx)
	attempts, err := r.store.CountExecutionResume(opCtx, rec.ChildID)
	cancel()
	if errors.Is(err, state.ErrNotFound) {
		// Claim released since the read; never resurrect it blindly.
		r.recoverUnclaimedBackgroundChild(ctx, child, rec, suspended)
		return
	}
	if err != nil {
		r.log.Error("agent: count background child resume attempts", "session", rec.ChildID, "error", err)
		return
	}

	if r.opts.MaxResumeAttempts >= 0 && attempts > int64(r.opts.MaxResumeAttempts) {
		// Same shared per-claim budget as root resumes: terminalize with
		// execution.failed and release the claim atomically, then notify parent.
		persist, persistCancel := persistContext(ctx)
		defer persistCancel()
		inputs := make([]state.EventInput, 0, 3)
		if latest, latestErr := r.store.LatestExecution(persist, rec.ChildID); latestErr != nil ||
			latest.Status != protocol.ExecutionStatusRunning {
			inputs = append(inputs, eventInput(protocol.EventExecutionStarted,
				&protocol.ExecutionStartedData{Model: r.opts.Model}))
		}
		inputs = append(inputs, eventInput(protocol.EventExecutionFailed,
			&protocol.ExecutionFailedData{Code: ResumeExhaustedCode, Message: ResumeExhaustedMessage}))
		if paused, ok := r.pauseOnError(persist, rec.ChildID); ok {
			inputs = append(inputs, paused)
		}
		_, err := r.store.AppendReleasingBatch(persist, rec.ChildID, inputs...)
		if err != nil {
			r.log.Error("agent: terminalize exhausted background child claim", "session", rec.ChildID, "error", err)
			return
		}
		r.log.Warn("agent: background child resume budget exhausted; failing without resume",
			"session", rec.ChildID, "attempts", attempts, "max_attempts", r.opts.MaxResumeAttempts)
		r.finishRecoveredSubagent(ctx, rec, state.BackgroundStatusError, "", ResumeExhaustedMessage, suspended)
		return
	}

	// Register the waiter BEFORE queueing resume so a fast turn cannot close
	// between scheduler admission and watcher start. resumeCmd runs the child
	// as a recovery actor (durable restart prompt, reset inbox item consumed
	// once, claim kept with its incremented resume_attempts counter).
	wait := r.registerWaiter(rec.ChildID)
	select {
	case r.cmds <- resumeCmd{sessionID: rec.ChildID, workspaceID: child.WorkspaceID}:
		go r.awaitBackgroundChild(child, rec, wait, suspended)
	case <-ctx.Done():
		r.unregisterWaiter(rec.ChildID, wait)
		return
	case <-r.rootContext().Done():
		r.unregisterWaiter(rec.ChildID, wait)
		return
	}
	r.log.Info("agent: resuming background subagent child after restart",
		"session", rec.ChildID, "attempt", attempts)
}

// recoverUnclaimedBackgroundChild handles a running marker whose child holds
// no execution claim. It never blindly re-runs a child that already reached a
// terminal execution; only a child that never opened an execution is woken.
func (r *Runtime) recoverUnclaimedBackgroundChild(ctx context.Context, child *state.Session, rec state.BackgroundNotification, suspended *stringSet) {
	latest, err := r.store.LatestExecution(ctx, rec.ChildID)
	switch {
	case err == nil && latest.Status != protocol.ExecutionStatusRunning:
		outcome := r.childOutcome(ctx, rec.ChildID)
		status, output, errText := backgroundOutcomeFields(outcome)
		if uErr := r.store.UpdateBackgroundNotification(ctx, rec.NotificationID, status, output, errText); uErr != nil &&
			!errors.Is(uErr, state.ErrNotFound) {
			r.log.Warn("agent: update unclaimed background child marker", "session", rec.ChildID, "error", uErr)
		}
		r.finishRecoveredSubagent(ctx, rec, status, output, errText, suspended)
	case err != nil && !errors.Is(err, state.ErrNotFound):
		r.log.Warn("agent: read background child execution", "session", rec.ChildID, "error", err)
	default:
		// Never executed before crash (no claim and no execution row): normal
		// fresh start under a new claim, with the completion watcher attached.
		if r.store.InboxPaused(ctx, rec.ChildID) {
			return
		}
		wait := r.registerWaiter(rec.ChildID)
		go r.awaitBackgroundChild(child, rec, wait, suspended)
		r.Wake(ctx, rec.ChildID, child.WorkspaceID)
	}
}

func (r *Runtime) finishRecoveredSubagent(ctx context.Context, rec state.BackgroundNotification, status state.BackgroundStatus, output, errText string, suspended *stringSet) {
	// OpenCode V2 suspended set: a completion admitted while its parent is
	// itself suspended for restart recovery uses resume:false; otherwise it
	// wakes the idle parent like a normal background completion.
	wake := !suspended.has(rec.ParentID)
	if err := r.deliverSubagentNotification(ctx, rec, status, output, errText, wake); err != nil &&
		!errors.Is(err, state.ErrNotFound) {
		r.log.Warn("agent: deliver recovered subagent notification", "child", rec.ChildID, "error", err)
	}
}

// awaitBackgroundChild is the live/recovered background completion watcher.
// During server shutdown it leaves the running marker and child claim in
// place so the next server resumes the child instead of reporting a bogus
// cancellation.
func (r *Runtime) awaitBackgroundChild(child *state.Session, rec state.BackgroundNotification, wait chan struct{}, suspended *stringSet) {
	defer r.unregisterWaiter(rec.ChildID, wait)
	select {
	case <-wait:
	case <-r.rootContext().Done():
		return
	}
	if !r.Accepting() {
		return
	}

	ctx, cancel := persistContext(context.Background())
	defer cancel()
	outcome := r.childOutcome(ctx, rec.ChildID)
	status, output, errText := backgroundOutcomeFields(outcome)
	if err := r.store.UpdateBackgroundNotification(ctx, rec.NotificationID, status, output, errText); err != nil &&
		!errors.Is(err, state.ErrNotFound) {
		// Keep trying admission: AdmitBackgroundNotification commits text and
		// marker deletion atomically. If admission also fails, the running
		// marker still lets restart recover the outcome from child history.
		r.log.Warn("agent: persist background subagent result", "child", rec.ChildID, "error", err)
	}

	// An interrupted child (user stop) is delivered without waking the parent
	// so the interrupt's pause is preserved. During startup recovery a parent
	// in the suspended set is not woken either.
	wake := outcome.State != tool.SubagentStateInterrupted
	if suspended != nil && suspended.has(rec.ParentID) {
		wake = false
	}
	if err := r.deliverSubagentNotification(ctx, rec, status, output, errText, wake); err != nil &&
		!errors.Is(err, state.ErrNotFound) {
		r.log.Warn("agent: deliver subagent result", "session", rec.ChildID, "parent", rec.ParentID, "error", err)
	}
}

// deliverSubagentNotification atomically admits the subagent note and clears
// its marker, then wakes the parent only after commit succeeded and wake is
// true.
func (r *Runtime) deliverSubagentNotification(ctx context.Context, rec state.BackgroundNotification, status state.BackgroundStatus, output, errText string, wake bool) error {
	text := subagentNotificationText(rec, status, output, errText)
	_, _, err := r.store.AdmitBackgroundNotification(ctx, rec.ParentID, rec.NotificationID, text,
		protocol.InboxDeliverySteer, state.InboxSource{Type: "subagent", ID: rec.ChildID}, r.opts.InboxLimit,
		state.WithMessageNotice(protocol.MessageNoticeSubagentNotification, rec.Description,
			protocol.SubagentNoticeMetadata{SessionID: rec.ChildID, Status: string(status)}))
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			r.dropBackgroundMarker(rec.NotificationID)
		}
		return err
	}
	if wake {
		r.Wake(context.Background(), rec.ParentID, childWorkspaceID(ctx, r.store, rec.ParentID))
	}
	return nil
}

func childWorkspaceID(ctx context.Context, store *state.Store, sessionID string) string {
	if session, err := store.GetSession(ctx, sessionID); err == nil {
		return session.WorkspaceID
	}
	return ""
}

func (r *Runtime) dropBackgroundMarker(notificationID string) {
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	_ = r.store.DeleteBackgroundNotification(ctx, notificationID)
}

func backgroundOutcomeFields(outcome *tool.SubagentOutcome) (state.BackgroundStatus, string, string) {
	switch outcome.State {
	case tool.SubagentStateCompleted:
		return state.BackgroundStatusCompleted, outcome.Text, ""
	case tool.SubagentStateFailed:
		errText := outcome.Message
		if errText == "" {
			errText = outcome.Code
		}
		if len(errText) > maxBackgroundErrorText {
			errText = errText[:maxBackgroundErrorText]
		}
		return state.BackgroundStatusError, "", errText
	default:
		return state.BackgroundStatusCancelled, "", ""
	}
}

func subagentNotificationText(rec state.BackgroundNotification, status state.BackgroundStatus, output, errText string) string {
	var text string
	switch status {
	case state.BackgroundStatusCompleted:
		text = output
		if strings.TrimSpace(text) == "" {
			text = subagentNoText
		}
	case state.BackgroundStatusError:
		text = errText
		if text == "" {
			text = subagentFailedText
		}
	default:
		text = subagentCancelText
	}
	return fmt.Sprintf("<subagent id=\"%s\" state=\"%s\" description=\"%s\">\n%s\n</subagent>\n",
		escapeBackgroundAttr(rec.ChildID), escapeBackgroundAttr(string(status)),
		escapeBackgroundAttr(rec.Description), text)
}

func escapeBackgroundAttr(value string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		"\"", "&quot;",
		"<", "&lt;",
		">", "&gt;",
	).Replace(value)
}
