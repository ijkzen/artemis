package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

const (
	// DefaultMaxResumeAttempts bounds automatic resumes of one uncompleted
	// execution claim. Like OpenCode V2's restart.ts, a claim resumes while the
	// freshly incremented durable count is <= MaxResumeAttempts and fails with
	// execution.failed once attempts > maxAttempts (the 11th attempt by default).
	DefaultMaxResumeAttempts = 10

	// ContinueAfterServerRestart is the durable synthetic prompt injected for a
	// resumed execution claim (OpenCode V2 CONTINUE_AFTER_SERVER_RESTART).
	ContinueAfterServerRestart = "The server restarted while you were working. Continue from where you left off without repeating completed work."

	// ResumeExhaustedCode is the execution.failed code written when a claim's
	// durable resume counter exceeds DefaultMaxResumeAttempts.
	ResumeExhaustedCode = "resume_exhausted"
	// ResumeExhaustedMessage is the upstream OpenCode V2 exhaustion message.
	ResumeExhaustedMessage = "Execution was interrupted repeatedly and will not be resumed automatically."
)

// Recover reconciles facts left open by a previous process before the server
// starts serving requests. It reports whether the previous process left state
// behind (open facts, released or kept child claims, or claimed root sessions),
// so the API can announce server.restarted on the next global feed attach.
//
// Open executions are closed as interrupted/server_restarted, assistant
// messages that were still streaming are completed with the text that was
// durably known (empty, because token deltas are never stored), open tool calls
// fail as server_restarted (never auto-approved), and delivering inbox items
// return to pending.
//
// Execution claims are deliberately independent of those open rows:
// reconciliation closes the old execution with its one terminal event without
// releasing a root session's claim, so ResumeSuspended can later open a fresh
// execution and resume the turn under the same claim and resume counter. Child
// session claims are released unless a durable running background subagent
// notification backs them: those claims are retained for background subagent
// recovery in ResumeSuspended, while an orphaned child with no recoverable
// background job has no live parent waiter to resume for.
func Recover(ctx context.Context, store *state.Store, logger *slog.Logger) (bool, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if !store.HasExclusiveLock() {
		return false, fmt.Errorf("%w: Recover requires the single-instance state lock", state.ErrLocked)
	}
	staleCompactions, err := store.FailRunningCompactions(ctx, "compaction.interrupted", "Compaction was interrupted")
	if err != nil {
		return false, err
	}

	rootClaims, err := store.SuspendedRootClaims(ctx)
	if err != nil {
		return false, err
	}
	recoverableChildren, err := store.RecoverableBackgroundChildIDs(ctx)
	if err != nil {
		return false, err
	}
	releasedChildren, err := store.ReleaseChildExecutionClaims(ctx, recoverableChildren...)
	if err != nil {
		return false, err
	}

	open, err := store.OpenExecutions(ctx)
	if err != nil {
		return false, err
	}
	delivering, err := store.DeliveringItems(ctx)
	if err != nil {
		return false, err
	}
	streaming, err := store.StreamingMessages(ctx)
	if err != nil {
		return false, err
	}
	if len(open) == 0 && len(delivering) == 0 && len(streaming) == 0 {
		if staleCompactions > 0 {
			logger.Warn("agent: settled stale running compactions as failed", "count", staleCompactions)
			return true, nil
		}
		if releasedChildren > 0 || len(rootClaims) > 0 || len(recoverableChildren) > 0 {
			logger.Info("agent: claims survived shutdown without open facts; resuming recoverable work",
				"root_claims", len(rootClaims), "child_claims_released", releasedChildren,
				"child_claims_kept", len(recoverableChildren))
			return true, nil
		}
		return false, nil
	}

	type facts struct {
		executions []state.Execution
		items      []state.InboxItem
		messages   []state.Message
	}
	bySession := map[string]*facts{}
	of := func(sessionID string) *facts {
		f := bySession[sessionID]
		if f == nil {
			f = &facts{}
			bySession[sessionID] = f
		}
		return f
	}
	for _, execution := range open {
		f := of(execution.SessionID)
		f.executions = append(f.executions, execution)
	}
	for _, item := range delivering {
		f := of(item.SessionID)
		f.items = append(f.items, item)
	}
	for _, message := range streaming {
		f := of(message.SessionID)
		f.messages = append(f.messages, message)
	}

	sessions := make([]string, 0, len(bySession))
	for sessionID := range bySession {
		sessions = append(sessions, sessionID)
	}
	sort.Strings(sessions)

	for _, sessionID := range sessions {
		f := bySession[sessionID]
		openCalls, err := store.OpenToolCalls(ctx, sessionID)
		if err != nil {
			return false, err
		}
		inputs := make([]state.EventInput, 0, len(f.messages)+len(openCalls)+len(f.items)+len(f.executions))
		for _, message := range f.messages {
			inputs = append(inputs, eventInput(protocol.EventMessageCompleted, &protocol.MessageCompletedData{
				MessageID: message.ID,
				Text:      message.Text,
			}))
		}
		for _, call := range openCalls {
			// A call that was running (or awaiting approval) when the process
			// died has no terminal fact. It is closed as failed rather than
			// left open; nothing is ever auto-approved or re-run here.
			inputs = append(inputs, eventInput(protocol.EventToolFailed, &protocol.ToolFailedData{
				ToolCallID: call.ToolCallID,
				Tool:       call.Tool,
				Error: protocol.ToolErrorData{
					Type:    "server_restarted",
					Message: "The server restarted before the tool call finished.",
				},
				Content: []protocol.ToolContentPart{{Type: "text",
					Text: "The server restarted before the tool call finished."}},
			}))
		}
		for _, item := range f.items {
			inputs = append(inputs, eventInput(protocol.EventInboxReset, &protocol.InboxResetData{ItemID: item.ID}))
		}
		for range f.executions {
			inputs = append(inputs, eventInput(protocol.EventExecutionInterrupted, &protocol.ExecutionInterruptedData{
				Reason: protocol.InterruptReasonServerRestarted,
			}))
		}
		// Plain AppendBatch: reconciling the old execution's server_restarted
		// terminal must NOT release the session's durable execution claim.
		if _, err := store.AppendBatch(ctx, sessionID, inputs...); err != nil {
			if errors.Is(err, state.ErrNotFound) {
				// The session was deleted between the read and the write.
				continue
			}
			return false, err
		}
		logger.Warn("agent: reconciled work left open by the previous process",
			"session", sessionID,
			"executions", len(f.executions),
			"inbox_items", len(f.items),
			"streaming_messages", len(f.messages),
			"open_tool_calls", len(openCalls),
		)
	}

	return true, nil
}

// ResumeSuspended resumes root sessions whose execution claim was never
// released — turns orphaned by a crash or SIGKILL, or interrupted by a graceful
// shutdown (which preserves the claim on purpose). It is called by the server
// after state.Open confirmed the single-instance lock and Runtime.Start ran,
// before the server serves external requests.
//
// The claim itself is never cleared here: only an execution terminal releases
// it (succeeded, failed, or non-shutdown interrupted). Each automatic resume
// durably increments the claim's resume counter BEFORE it runs, so a crash
// inside the resumed turn cannot dodge the budget. Once the incremented count
// exceeds MaxResumeAttempts (default 10, so the 11th attempt), the claim is
// terminalized with execution.failed(code=resume_exhausted) and released in
// one transaction instead of resuming, and no crash loop can form.
//
// Recovery is at-least-once: the runtime's one-actor-per-session rule prevents
// concurrent duplicate actors in this process, not repeated external side
// effects after a crash between an effect and its durable tool result. The
// injected durable prompt asks the model to reuse existing tool results and
// avoid repeating completed work.
func (r *Runtime) ResumeSuspended(ctx context.Context) error {
	if !r.store.HasExclusiveLock() {
		return fmt.Errorf("%w: ResumeSuspended requires the single-instance state lock", state.ErrLocked)
	}
	if !r.Accepting() {
		return errors.New("agent: ResumeSuspended requires a started, open runtime")
	}
	// Pending background notifications come first: shell notices (resume:false)
	// before subagent outcomes/resumes, all before root claim recovery so a
	// completion notice is durable before a root turn runs and an early child
	// completion cannot start a suspended parent ahead of its own claim resume.
	if err := r.recoverBackground(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		r.log.Error("agent: recover pending background notifications", "error", err)
	}
	claims, err := r.store.SuspendedRootClaims(ctx)
	if err != nil {
		return err
	}
	for _, claim := range claims {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !r.Accepting() {
			return nil
		}
		if r.Active(claim.SessionID) || r.store.InboxPaused(ctx, claim.SessionID) {
			// Already owned locally, or the queue is paused: respect pause and
			// leave both the claim and its counter untouched.
			continue
		}
		opCtx, cancel := persistContext(ctx)
		attempts, err := r.store.CountExecutionResume(opCtx, claim.SessionID)
		if err != nil {
			cancel()
			if errors.Is(err, state.ErrNotFound) {
				// Released or deleted since the list; nothing to resume.
				continue
			}
			r.log.Error("agent: count resume attempts", "session", claim.SessionID, "error", err)
			continue
		}

		if r.opts.MaxResumeAttempts >= 0 && attempts > int64(r.opts.MaxResumeAttempts) {
			inputs := make([]state.EventInput, 0, 3)
			// executions' terminal projection closes a running row; after
			// Recover normally none is open, so open and close one explicit
			// failed execution for this terminalized claim.
			if latest, latestErr := r.store.LatestExecution(opCtx, claim.SessionID); latestErr != nil ||
				latest.Status != protocol.ExecutionStatusRunning {
				inputs = append(inputs, eventInput(protocol.EventExecutionStarted,
					&protocol.ExecutionStartedData{Model: r.opts.Model}))
			}
			inputs = append(inputs, eventInput(protocol.EventExecutionFailed,
				&protocol.ExecutionFailedData{Code: ResumeExhaustedCode, Message: ResumeExhaustedMessage}))
			if paused, ok := r.pauseOnError(opCtx, claim.SessionID); ok {
				inputs = append(inputs, paused)
			}
			_, err := r.store.AppendReleasingBatch(opCtx, claim.SessionID, inputs...)
			cancel()
			if err != nil {
				r.log.Error("agent: terminalize exhausted execution claim", "session", claim.SessionID, "error", err)
				continue
			}
			r.log.Warn("agent: execution resume budget exhausted; failing without resume",
				"session", claim.SessionID, "attempts", attempts, "max_attempts", r.opts.MaxResumeAttempts)
			continue
		}
		cancel()

		select {
		case r.cmds <- resumeCmd{sessionID: claim.SessionID, workspaceID: claim.WorkspaceID}:
			r.log.Info("agent: resuming claimed session after restart",
				"session", claim.SessionID, "attempt", attempts)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	claimed := make(map[string]bool, len(claims))
	for _, claim := range claims {
		claimed[claim.SessionID] = true
	}
	r.recoverPendingMoves(ctx, claimed)
	r.recoverPendingCompactionControls(ctx, claimed)
	return nil
}
