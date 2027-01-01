package agent

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// StartSubagent implements tool.SubagentStarter. It resolves the selected
// profile, validates model references before child-session side effects, and
// either creates a direct child or continues an existing direct child. A child
// receives its task prompt; the parent's conversation is never copied.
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
	profiles, err := r.subagentProfiles(ctx, parent.WorkspaceID, parent.ID)
	if err != nil {
		return nil, &tool.Error{Type: "subagent_unavailable", Message: "The subagent profiles could not be loaded."}
	}
	selected, err := selectableSubagentProfile(profiles, req.Agent)
	if err != nil {
		return nil, err
	}

	var existing *state.Session
	if req.SessionID != "" {
		child, getErr := r.store.GetSession(ctx, req.SessionID)
		if errors.Is(getErr, state.ErrNotFound) {
			return nil, &tool.Error{Type: "subagent_not_found", Message: fmt.Sprintf("Subagent session not found: %s", req.SessionID)}
		}
		if getErr != nil {
			return nil, fmt.Errorf("agent: read subagent session: %w", getErr)
		}
		if child.ParentID != parent.ID {
			return nil, &tool.Error{
				Type:    "invalid_child_session",
				Message: fmt.Sprintf("Session %s is not a child of the current session", child.ID),
			}
		}
		existing = child
	}

	model, err := r.subagentModelForRequest(ctx, parent, selected, existing, req.Model)
	if err != nil {
		return nil, err
	}
	child, item, created, err := r.admitSubagent(ctx, parent, selected.ID, existing, model, req)
	if err != nil {
		return nil, err
	}
	// The call is racing the parent's interrupt. A fresh child nobody will run
	// is removed; an existing child keeps its history and is stopped instead.
	if err := ctx.Err(); err != nil {
		if created {
			r.discardChild(child.ID)
		} else {
			r.Interrupt(child.ID)
		}
		return nil, err
	}

	if req.Background {
		if err := r.startBackgroundChild(child, selected.ID, req.Description); err != nil {
			if created {
				r.discardChild(child.ID)
			}
			return nil, &tool.Error{
				Type:    "subagent_unavailable",
				Message: "The background subagent could not be persisted before starting.",
			}
		}
		if req.OnStarted != nil {
			req.OnStarted(child.ID)
		}
		return &tool.SubagentOutcome{SessionID: child.ID, State: tool.SubagentStateStarted}, nil
	}
	if req.OnStarted != nil {
		req.OnStarted(child.ID)
	}
	// Like V2's Job.block on a backgrounded job, joining work that already owns
	// a background notification hands it back as running rather than racing a
	// second completion report.
	if !created && r.hasRunningBackgroundSubagent(ctx, child.ID) {
		r.Wake(ctx, child.ID, child.WorkspaceID)
		return &tool.SubagentOutcome{SessionID: child.ID, State: tool.SubagentStateStarted}, nil
	}
	entry := &foregroundSubagent{
		child: child, agentID: selected.ID, description: req.Description, handoff: make(chan struct{}),
	}
	r.registerForegroundSubagent(parent.ID, entry)
	return r.runChildForeground(ctx, child, item.ID, created, entry)
}

// ResolveSubagentAgent implements tool.SubagentAgentResolver for permission
// checks that run before StartSubagent.
func (r *Runtime) ResolveSubagentAgent(ctx context.Context, workspaceID, sessionID, agentID string) (string, error) {
	profiles, err := r.subagentProfiles(ctx, workspaceID, sessionID)
	if err != nil {
		return "", &tool.Error{Type: "subagent_unavailable", Message: "The subagent profiles could not be loaded."}
	}
	selected, err := selectableSubagentProfile(profiles, agentID)
	if err != nil {
		return "", err
	}
	return selected.ID, nil
}

func (r *Runtime) subagentProfiles(ctx context.Context, workspaceID, sessionID string) (map[string]definition.Agent, error) {
	if r.opts.SubagentProfiles != nil {
		return r.opts.SubagentProfiles(ctx, workspaceID, sessionID)
	}
	set := definition.LoadAgents(definition.Options{})
	return set.Agents, nil
}

func selectableSubagentProfile(profiles map[string]definition.Agent, agentID string) (definition.Agent, error) {
	profile, ok := profiles[agentID]
	if !ok || agentID == "" {
		return definition.Agent{}, &tool.Error{Type: "unknown_agent", Message: "Unknown agent: " + agentID}
	}
	if profile.ID == "" {
		profile.ID = agentID
	}
	if profile.Hidden || profile.Mode == definition.ModePrimary ||
		(profile.Mode != definition.ModeSubagent && profile.Mode != definition.ModeAll) {
		return definition.Agent{}, &tool.Error{
			Type:    "invalid_agent",
			Message: fmt.Sprintf("Agent %s cannot run as a subagent", profile.ID),
		}
	}
	return profile, nil
}

func (r *Runtime) validateSubagentModel(ctx context.Context, workspaceID, raw string) (string, error) {
	if r.opts.SubagentValidateModel != nil {
		normalized, err := r.opts.SubagentValidateModel(ctx, workspaceID, raw)
		if err != nil {
			return "", subagentModelError(err)
		}
		return normalized, nil
	}
	ref, err := catalog.ParseReference(raw)
	if err != nil {
		return "", subagentModelError(err)
	}
	return ref.String(), nil
}

func subagentModelError(err error) error {
	var toolErr *tool.Error
	if errors.As(err, &toolErr) {
		return toolErr
	}
	var catalogErr *catalog.Error
	if errors.As(err, &catalogErr) {
		return &tool.Error{Type: catalogErr.Code, Message: catalogErr.Message}
	}
	return &tool.Error{Type: "model_unavailable", Message: err.Error()}
}

// subagentModelForRequest resolves the child's model+thought-level pair as
// one `provider/model[#variant]` reference: an explicit tool `model` wins;
// otherwise a profile with a model set supplies its coupled pair
// (`model` + `#thoughtLevel`); an unmodelled profile ("inherit default") uses
// the parent session's pair. Continuation of the same profile without an
// explicit model leaves the child's existing pin untouched; switching profiles
// to one with a model set re-pins the new profile's pair.
func (r *Runtime) subagentModelForRequest(ctx context.Context, parent *state.Session, selected definition.Agent,
	existing *state.Session, override string) (string, error) {
	if override != "" {
		return r.validateSubagentModel(ctx, parent.WorkspaceID, override)
	}
	if existing != nil {
		if existing.AgentID != selected.ID && selected.Model != "" {
			return r.validateSubagentModel(ctx, parent.WorkspaceID, selected.ModelReference())
		}
		return "", nil
	}
	if selected.Model != "" {
		return r.validateSubagentModel(ctx, parent.WorkspaceID, selected.ModelReference())
	}
	if parent.Model != "" {
		return parent.Model, nil
	}
	if r.opts.ModelForSession != nil {
		return r.opts.ModelForSession(ctx, parent.ID), nil
	}
	return "", nil
}

// admitSubagent checks depth/fan-out and persists the agent/model switch and
// prompt admission in one critical section. A continuation steers the running
// child so the admitted item is handled inside its current execution when
// possible, or by the next turn when it arrived too late.
func (r *Runtime) admitSubagent(ctx context.Context, parent *state.Session, agentID string,
	existing *state.Session, model string, req tool.SubagentRequest) (*state.Session, *state.InboxItem, bool, error) {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()

	if childDepth := parent.Depth + 1; childDepth > r.opts.MaxSubagentDepth {
		return nil, nil, false, &tool.Error{
			Type: "depth_exceeded",
			Message: fmt.Sprintf("The subagent depth limit (%d) is reached; a child session cannot spawn another subagent.",
				r.opts.MaxSubagentDepth),
		}
	}

	created := false
	var (
		child *state.Session
		err   error
	)
	if existing == nil {
		var active int
		active, err = r.store.ActiveChildCount(ctx, parent.ID)
		if err != nil {
			return nil, nil, false, fmt.Errorf("agent: count active subagents: %w", err)
		}
		if active >= r.opts.MaxSubagentFanOut {
			return nil, nil, false, &tool.Error{
				Type: "fanout_exceeded",
				Message: fmt.Sprintf("This session already has %d active subagents; the limit is %d.",
					active, r.opts.MaxSubagentFanOut),
			}
		}
		child, err = r.store.CreateChildSession(ctx, parent.ID, req.Description, agentID)
		if err != nil {
			return nil, nil, false, fmt.Errorf("agent: create subagent session: %w", err)
		}
		created = true
	} else {
		child, err = r.store.GetSession(ctx, existing.ID)
		if err != nil {
			return nil, nil, false, fmt.Errorf("agent: read subagent session: %w", err)
		}
		if child.ParentID != parent.ID {
			return nil, nil, false, &tool.Error{
				Type:    "invalid_child_session",
				Message: fmt.Sprintf("Session %s is not a child of the current session", child.ID),
			}
		}
		if child.AgentID != agentID {
			child, err = r.store.SetSessionAgent(ctx, child.ID, agentID)
			if err != nil {
				return nil, nil, false, fmt.Errorf("agent: switch subagent agent: %w", err)
			}
		}
	}

	cleanup := func() {
		if created {
			r.discardChild(child.ID)
		}
	}
	if model != "" && (created || child.Model != model || !child.ModelOverride) {
		child, err = r.store.SetSessionOverrideModel(ctx, child.ID, model)
		if err != nil {
			cleanup()
			return nil, nil, false, fmt.Errorf("agent: set subagent model: %w", err)
		}
	}
	prompt := state.Prompt{Text: req.Prompt, Delivery: protocol.InboxDeliveryQueue}
	if !created {
		prompt.Delivery = protocol.InboxDeliverySteer
	}
	if req.AutomationTurn {
		// A child of a scheduled automation run inherits the mutation-tool
		// restriction only; it gets no automation identity and no run source
		// marker in its transcript.
		prompt.Source = state.InboxSource{Type: state.InboxSourceAutomation}
	}
	if !created {
		// A continuation explicitly asks this child to work again: clear a
		// prior user-stop/failure queue pause so the steer is not stranded.
		if err := r.store.ResumeInbox(ctx, child.ID); err != nil {
			return nil, nil, false, fmt.Errorf("agent: resume subagent inbox: %w", err)
		}
	}
	_, item, err := r.store.AdmitPrompt(ctx, child.ID, prompt, r.opts.InboxLimit)
	if err != nil {
		cleanup()
		return nil, nil, false, fmt.Errorf("agent: admit subagent prompt: %w", err)
	}
	return child, item, created, nil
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

// runChildForeground runs or joins a child execution and waits until the
// admitted item has reached a terminal turn boundary and the actor has flushed
// its execution outcome, unless entry is handed off to background first. A
// handoff leaves the child running and returns State=started; foreground
// cancellation interrupts the child only while it is still unconverted.
// Foreground actors start directly outside the scheduler wake queue because
// the parent blocks in this call until the child finishes or is handed off.
func (r *Runtime) runChildForeground(ctx context.Context, child *state.Session, itemID string, created bool, entry *foregroundSubagent) (*tool.SubagentOutcome, error) {
	r.Wake(ctx, child.ID, child.WorkspaceID)
	for {
		wait := r.registerWaiter(child.ID)
		item, itemErr := r.store.GetInboxItem(ctx, itemID)
		open := itemErr == nil && item.State != protocol.InboxStateConsumed
		if itemErr != nil && !errors.Is(itemErr, state.ErrNotFound) {
			r.unregisterWaiter(child.ID, wait)
			if r.releaseForegroundSubagent(child.ParentID, entry) {
				return subagentStartedOutcome(child.ID), nil
			}
			// A scheduler wake may have started the child before this read
			// failed (including a parent cancel landing on the read). Stop
			// it so an abandoned foreground call never leaves an actor behind.
			r.Interrupt(child.ID)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("agent: read subagent inbox item: %w", itemErr)
		}
		active := r.Active(child.ID)
		if !open {
			if !active {
				r.unregisterWaiter(child.ID, wait)
				if r.releaseForegroundSubagent(child.ParentID, entry) {
					return subagentStartedOutcome(child.ID), nil
				}
				readCtx, cancel := persistContext(ctx)
				outcome := r.childOutcome(readCtx, child.ID)
				cancel()
				return outcome, nil
			}
		} else if !active {
			if r.store.InboxPaused(ctx, child.ID) {
				r.unregisterWaiter(child.ID, wait)
				if r.releaseForegroundSubagent(child.ParentID, entry) {
					return subagentStartedOutcome(child.ID), nil
				}
				readCtx, cancel := persistContext(ctx)
				outcome := r.childOutcome(readCtx, child.ID)
				cancel()
				return outcome, nil
			}
			if !r.startActor(child.ID, child.WorkspaceID) {
				r.unregisterWaiter(child.ID, wait)
				if r.Active(child.ID) {
					continue
				}
				if r.releaseForegroundSubagent(child.ParentID, entry) {
					return subagentStartedOutcome(child.ID), nil
				}
				if created {
					r.discardChild(child.ID)
				}
				return nil, &tool.Error{Type: "subagent_unavailable", Message: "The server cannot start the subagent right now."}
			}
		}

		select {
		case <-entry.handoff:
			r.unregisterWaiter(child.ID, wait)
			r.releaseForegroundSubagent(child.ParentID, entry)
			return subagentStartedOutcome(child.ID), nil
		case <-wait:
			r.unregisterWaiter(child.ID, wait)
			continue
		case <-ctx.Done():
			r.unregisterWaiter(child.ID, wait)
			if r.releaseForegroundSubagent(child.ParentID, entry) {
				return subagentStartedOutcome(child.ID), nil
			}
			// The parent's interrupt cascades to the child, which survives with
			// its transcript and interrupted execution record.
			r.Interrupt(child.ID)
			return nil, ctx.Err()
		case <-r.rootContext().Done():
			r.unregisterWaiter(child.ID, wait)
			if r.releaseForegroundSubagent(child.ParentID, entry) {
				return subagentStartedOutcome(child.ID), nil
			}
			r.Interrupt(child.ID)
			return nil, &tool.Error{Type: "subagent_unavailable", Message: "The server is shutting down."}
		}
	}
}

func (r *Runtime) hasRunningBackgroundSubagent(ctx context.Context, childID string) bool {
	r.bgSubagentMu.Lock()
	defer r.bgSubagentMu.Unlock()
	_, ok := r.runningBackgroundMarkerLocked(ctx, childID)
	return ok
}

func (r *Runtime) runningBackgroundMarkerLocked(ctx context.Context, childID string) (*state.BackgroundNotification, bool) {
	markers, err := r.store.ListBackgroundNotifications(ctx)
	if err != nil {
		return nil, false
	}
	for i := range markers {
		marker := &markers[i]
		if marker.Kind == state.BackgroundKindSubagent && marker.ChildID == childID &&
			marker.Status == state.BackgroundStatusRunning {
			return marker, true
		}
	}
	return nil, false
}

// startBackgroundChild persists a recoverable marker carrying the selected
// agent and this call's description before waking the child. At most one live
// watcher runs per child; repeated background continuations update the marker
// rather than adding duplicate notifications.
func (r *Runtime) startBackgroundChild(child *state.Session, agentID, description string) error {
	r.bgSubagentMu.Lock()
	defer r.bgSubagentMu.Unlock()

	rec := state.BackgroundNotification{
		NotificationID: protocol.NewID(protocol.PrefixMessage),
		JobID:          child.ID,
		Kind:           state.BackgroundKindSubagent,
		SessionID:      child.ParentID,
		ParentID:       child.ParentID,
		ChildID:        child.ID,
		Agent:          agentID,
		Description:    description,
		Status:         state.BackgroundStatusRunning,
	}
	if existing, ok := r.runningBackgroundMarkerLocked(context.Background(), child.ID); ok {
		rec.NotificationID = existing.NotificationID
		rec.CreatedMs = existing.CreatedMs
	}
	pctx, cancel := persistContext(context.Background())
	err := r.store.PutBackgroundNotification(pctx, rec)
	cancel()
	if err != nil {
		return fmt.Errorf("agent: persist background subagent marker: %w", err)
	}
	if !r.bgSubagentWatchers[child.ID] {
		r.bgSubagentWatchers[child.ID] = true
		go r.watchLiveBackgroundChild(child.ID, child.WorkspaceID, rec.NotificationID)
	}
	return nil
}

// watchLiveBackgroundChild delivers once the child has no more open work (or
// its queue is paused by a stop/failure) and no actor is running. Checking under
// bgSubagentMu prevents a concurrent background continuation from reusing a
// marker that this watcher is in the middle of deleting.
func (r *Runtime) watchLiveBackgroundChild(childID, workspaceID, notificationID string) {
	defer func() {
		r.bgSubagentMu.Lock()
		delete(r.bgSubagentWatchers, childID)
		r.bgSubagentMu.Unlock()
	}()

	for {
		wait := r.registerWaiter(childID)
		r.bgSubagentMu.Lock()
		ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
		rec, recErr := r.store.BackgroundNotification(ctx, notificationID)
		items, itemsErr := r.store.ListInbox(ctx, childID)
		active := r.Active(childID)
		paused := r.store.InboxPaused(ctx, childID)
		if recErr != nil || itemsErr != nil {
			cancel()
			r.bgSubagentMu.Unlock()
			r.unregisterWaiter(childID, wait)
			return
		}
		if !active && (len(items) == 0 || paused) {
			outcome := r.childOutcome(ctx, childID)
			status, output, errText := backgroundOutcomeFields(outcome)
			if err := r.store.UpdateBackgroundNotification(ctx, rec.NotificationID, status, output, errText); err != nil &&
				!errors.Is(err, state.ErrNotFound) {
				r.log.Warn("agent: persist background subagent result", "child", childID, "error", err)
			}
			wake := outcome.State != tool.SubagentStateInterrupted
			if err := r.deliverSubagentNotification(ctx, *rec, status, output, errText, wake); err != nil &&
				!errors.Is(err, state.ErrNotFound) {
				r.log.Warn("agent: deliver subagent result", "session", childID, "error", err)
			}
			cancel()
			r.bgSubagentMu.Unlock()
			r.unregisterWaiter(childID, wait)
			return
		}
		cancel()
		r.bgSubagentMu.Unlock()

		if !active && len(items) > 0 && !paused {
			r.Wake(context.Background(), childID, workspaceID)
		}
		select {
		case <-wait:
			r.unregisterWaiter(childID, wait)
		case <-r.rootContext().Done():
			r.unregisterWaiter(childID, wait)
			return
		}
	}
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

// subagentToolDescription appends the sorted non-primary, non-hidden profiles
// that the current agent's permission rules do not deny.
func (r *Runtime) subagentToolDescription(ctx context.Context, base, workspaceID, sessionID, agentID string, agentRules []permission.Rule) string {
	profiles, err := r.subagentProfiles(ctx, workspaceID, sessionID)
	if err != nil {
		r.log.Warn("agent: load subagent profiles for tool description", "workspace", workspaceID, "error", err)
		return base
	}
	if agentRules == nil {
		if parent, ok := profiles[agentID]; ok {
			agentRules = parent.Rules
		}
	}
	ids := make([]string, 0, len(profiles))
	for id, profile := range profiles {
		if profile.Hidden || profile.Mode == definition.ModePrimary ||
			(profile.Mode != definition.ModeSubagent && profile.Mode != definition.ModeAll) {
			continue
		}
		if r.subagentDenied(workspaceID, id, agentRules) {
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return base
	}
	sort.Strings(ids)
	var description strings.Builder
	description.WriteString(base)
	description.WriteString("\n\nAvailable subagents:")
	for _, id := range ids {
		text := strings.TrimSpace(profiles[id].Description)
		if text == "" {
			text = "This subagent should only be called when explicitly requested."
		}
		fmt.Fprintf(&description, "\n- %s: %s", id, text)
	}
	return description.String()
}

func (r *Runtime) subagentDenied(workspaceID, agentID string, agentRules []permission.Rule) bool {
	if r.opts.SubagentDenied != nil {
		return r.opts.SubagentDenied(workspaceID, agentID, agentRules)
	}
	evaluator := permission.NewEvaluator(permission.Config{Agent: agentRules})
	return evaluator.PolicyDenies(permission.ActionSubagent, agentID, false) ||
		evaluator.Evaluate(permission.ActionSubagent, []string{agentID}, false).Effect == permission.Deny
}

// rootContext returns the runtime's root context under the lock.
func (r *Runtime) rootContext() context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ctx
}
