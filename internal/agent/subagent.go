package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// StartSubagent implements tool.SubagentStarter: it creates a child session,
// admits the task prompt, and either runs the child inside the parent's slot
// (foreground) or hands it to the scheduler (background). The child receives
// only the task prompt; the parent's conversation is never copied.
func (r *Runtime) StartSubagent(ctx context.Context, req tool.SubagentRequest) (*tool.SubagentOutcome, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	parent, err := r.store.GetSession(ctx, req.ParentSessionID)
	if err != nil {
		return nil, fmt.Errorf("agent: read subagent parent: %w", err)
	}
	if !r.Accepting() {
		return nil, &tool.Error{Type: "subagent_unavailable", Message: "The server is shutting down and cannot start a subagent."}
	}
	child, err := r.spawnChild(ctx, parent, req)
	if err != nil {
		return nil, err
	}
	// The spawn is racing the parent's interrupt. The child exists before the
	// parent's context was cancelled, so stop it explicitly rather than let it
	// run without a parent.
	if err := ctx.Err(); err != nil {
		r.discardChild(child.ID)
		return nil, err
	}

	if req.Background {
		if err := r.startBackgroundChild(child, req.Description); err != nil {
			r.discardChild(child.ID)
			return nil, &tool.Error{
				Type:    "subagent_unavailable",
				Message: "The background subagent could not be persisted before starting.",
			}
		}
		return &tool.SubagentOutcome{SessionID: child.ID, State: tool.SubagentStateStarted}, nil
	}
	return r.runChildForeground(ctx, child)
}

// spawnChild validates the depth and fan-out limits and admits one child in a
// single critical section, so two concurrent spawns cannot both pass the
// check and exceed the bound.
func (r *Runtime) spawnChild(ctx context.Context, parent *state.Session, req tool.SubagentRequest) (*state.Session, error) {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()

	if childDepth := parent.Depth + 1; childDepth > r.opts.MaxSubagentDepth {
		return nil, &tool.Error{
			Type: "depth_exceeded",
			Message: fmt.Sprintf("The subagent depth limit (%d) is reached; a child session cannot spawn another subagent.",
				r.opts.MaxSubagentDepth),
		}
	}
	active, err := r.store.ActiveChildCount(ctx, parent.ID)
	if err != nil {
		return nil, fmt.Errorf("agent: count active subagents: %w", err)
	}
	if active >= r.opts.MaxSubagentFanOut {
		return nil, &tool.Error{
			Type: "fanout_exceeded",
			Message: fmt.Sprintf("This session already has %d active subagents; the limit is %d.",
				active, r.opts.MaxSubagentFanOut),
		}
	}

	// The child inherits the parent's agent profile: CreateChildSession copies
	// it when no explicit agent is given. The gate therefore evaluates the same
	// rules for both sessions, so a child can never hold a broader permission
	// than its parent. The profile-level intersection lands with agent
	// definitions (#50).
	child, err := r.store.CreateChildSession(ctx, parent.ID, req.Description, "")
	if err != nil {
		return nil, fmt.Errorf("agent: create subagent session: %w", err)
	}
	if req.Model != "" {
		childID := child.ID
		updated, err := r.store.SetSessionOverrideModel(ctx, childID, req.Model)
		if err != nil {
			r.discardChild(childID)
			return nil, fmt.Errorf("agent: set subagent model: %w", err)
		}
		child = updated
	}
	prompt := state.Prompt{
		Text:     req.Prompt,
		Delivery: protocol.InboxDeliveryQueue,
	}
	if req.AutomationTurn {
		// A child of a scheduled automation run inherits the mutation-tool
		// restriction only; it gets no automation identity and no run source
		// marker in its transcript.
		prompt.Source = state.InboxSource{Type: state.InboxSourceAutomation}
	}
	if _, _, err := r.store.AdmitPrompt(ctx, child.ID, prompt, r.opts.InboxLimit); err != nil {
		r.discardChild(child.ID)
		return nil, fmt.Errorf("agent: admit subagent prompt: %w", err)
	}
	return child, nil
}

// discardChild stops and removes a child whose spawn never reached the
// runtime, so a cancelled or shutting-down spawn leaves no orphaned session
// with a prompt nobody will run.
func (r *Runtime) discardChild(childID string) {
	r.Interrupt(childID)
	ctx, cancel := persistContext(context.Background())
	defer cancel()
	if err := r.store.DeleteSession(ctx, childID); err != nil && !errors.Is(err, state.ErrNotFound) {
		r.log.Warn("agent: discard subagent session", "session", childID, "error", err)
	}
}

// runChildForeground runs the child inside the parent's runtime slot: the
// parent is blocked on this tool call, so a second slot would only deadlock a
// workspace whose slots are held by waiting parents. Background children take
// their own scheduler slot.
func (r *Runtime) runChildForeground(ctx context.Context, child *state.Session) (*tool.SubagentOutcome, error) {
	wait := r.registerWaiter(child.ID)
	defer r.unregisterWaiter(child.ID, wait)
	if !r.startActor(child.ID, child.WorkspaceID, false) {
		r.discardChild(child.ID)
		return nil, &tool.Error{Type: "subagent_unavailable", Message: "The server cannot start the subagent right now."}
	}
	select {
	case <-wait:
		// Read the durable outcome with a context detached from the parent's:
		// the child is done, and an interrupt racing the signal must not turn
		// a completed result into an empty one.
		readCtx, cancel := persistContext(ctx)
		defer cancel()
		return r.childOutcome(readCtx, child.ID), nil
	case <-ctx.Done():
		// The parent's interrupt cascades: stop the child before the tool call
		// reports the abort.
		r.Interrupt(child.ID)
		return nil, ctx.Err()
	case <-r.rootContext().Done():
		r.Interrupt(child.ID)
		return nil, &tool.Error{Type: "subagent_unavailable", Message: "The server is shutting down."}
	}
}

// startBackgroundChild persists a recoverable notification marker before the
// child is queued in the scheduler, and attaches a completion watcher that
// persists the result and admits it to the parent inbox (clearing the marker
// atomically). Across a restart, recoverBackground restores the marker and
// resumes a still-running child claim rather than losing the notification.
func (r *Runtime) startBackgroundChild(child *state.Session, description string) error {
	rec := state.BackgroundNotification{
		NotificationID: protocol.NewID(protocol.PrefixMessage),
		JobID:          child.ID,
		Kind:           state.BackgroundKindSubagent,
		SessionID:      child.ParentID,
		ParentID:       child.ParentID,
		ChildID:        child.ID,
		Agent:          child.AgentID,
		Description:    description,
		Status:         state.BackgroundStatusRunning,
	}
	pctx, cancel := persistContext(context.Background())
	err := r.store.PutBackgroundNotification(pctx, rec)
	cancel()
	if err != nil {
		return fmt.Errorf("agent: persist background subagent marker: %w", err)
	}

	wait := r.registerWaiter(child.ID)
	go r.awaitBackgroundChild(child, rec, wait, nil)
	r.Wake(context.Background(), child.ID, child.WorkspaceID)
	return nil
}

// childOutcome builds the bounded report a parent receives for one finished
// child execution.
func (r *Runtime) childOutcome(ctx context.Context, childID string) *tool.SubagentOutcome {
	outcome := &tool.SubagentOutcome{SessionID: childID, State: tool.SubagentStateInterrupted}
	if messages, err := r.store.ListMessages(ctx, childID); err == nil {
		for i := len(messages) - 1; i >= 0; i-- {
			message := messages[i]
			if message.Role == protocol.MessageRoleAssistant && message.Status == protocol.MessageStatusComplete {
				outcome.Text = message.Text
				break
			}
		}
	} else {
		r.log.Warn("agent: read subagent messages", "session", childID, "error", err)
	}

	execution, err := r.store.LatestExecution(ctx, childID)
	switch {
	case err != nil:
		outcome.Message = "the execution record is unavailable"
	case execution.Status == protocol.ExecutionStatusSucceeded:
		outcome.State = tool.SubagentStateCompleted
	case execution.Status == protocol.ExecutionStatusFailed:
		outcome.State = tool.SubagentStateFailed
		outcome.Code = execution.Code
		outcome.Message = execution.Message
	default:
		outcome.State = tool.SubagentStateInterrupted
		outcome.Message = string(execution.Reason)
		if outcome.Message == "" {
			outcome.Message = "interrupted"
		}
	}
	return outcome
}

// rootContext returns the runtime's root context under the lock.
func (r *Runtime) rootContext() context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ctx
}
