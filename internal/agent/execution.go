package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"runtime/debug"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/internal/todo"
	"github.com/ijkzen/artemis/protocol"
)

var (
	// errInactivity reports a provider stream that sent nothing for the
	// inactivity timeout. runStep retries it when safe; only exhaustion (or
	// unresumable state) closes the execution as interrupted/inactivity.
	errInactivity = errors.New("agent: provider stream is inactive")
	// errInterrupted reports that the running execution was stopped.
	errInterrupted = errors.New("agent: execution was interrupted")
)

// continuationPrompt asks the model to resume a response that was cut off by
// a retry after partial output.
const continuationPrompt = "The previous response was interrupted. Continue from where you left off without repeating completed content."

// Output-token-limit and empty-completion recovery bounds per turn. They are
// deliberately small and per-turn totals so a misbehaving model can never loop
// unboundedly on continuation nudges.
const (
	maxOutputLengthContinuations = 3
	maxEmptyTurnContinuations    = 2
)

const outputLimitContinuationPrompt = "Output token limit hit. Resume directly — no apology, no recap of what you were doing. Pick up where the cut happened and break remaining work into smaller pieces; keep tool arguments compact."

const emptyCompletionNudgePrompt = "Your previous response contained no answer text and made no tool calls. Do not return thinking only: either call a tool to make progress on the task, or write your final answer concisely now."

// maxFailureDetail bounds the provider text stored in an execution.failed
// event. Provider errors are sanitized by the adapters; the runtime enforces
// the size and single-line shape so a durable event cannot carry a wall of
// remote text.
const maxFailureDetail = 512

func sanitizeFailure(message string) string {
	message = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return ' '
		}
		return r
	}, message)
	if len(message) > maxFailureDetail {
		message = message[:maxFailureDetail] + "..."
	}
	return message
}

// persistTimeout bounds a durable write made while flushing an interrupted
// execution. The write context is detached from the canceled request context.
const persistTimeout = 5 * time.Second

// turnFailure is a terminal failure of one turn.
type turnFailure struct {
	code    string
	message string
}

func (e *turnFailure) Error() string {
	return fmt.Sprintf("agent: turn failed: %s: %s", e.code, e.message)
}

func jitter() float64 {
	return rand.Float64()
}

// persistContext detaches a durable write from ctx's cancellation, so an
// interrupt or shutdown can still flush the terminal events it caused.
func persistContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), persistTimeout)
}

func eventInput(eventType string, data protocol.EventData) state.EventInput {
	raw, err := json.Marshal(data)
	if err != nil {
		// Event payloads are plain structs with string and integer fields.
		panic("agent: encode " + eventType + ": " + err.Error())
	}
	return state.EventInput{Type: eventType, Version: protocol.EventVersion1, Data: raw}
}

// execute drains the session's inbox in one execution. It returns true when
// the execution ended interrupted, which pauses auto-dispatch until a new
// wake.
func (r *Runtime) execute(ctx context.Context, sessionID, workspaceID string, execution *activeExecution) (pause bool) {
	// Register root trace close BEFORE the recover defer so LIFO runs panic
	// recovery (partial message flush + terminal persistence) first and closes
	// the root span last, after every child span has ended.
	trace := newExecTrace(r.opts.Telemetry, sessionID)
	if trace != nil {
		ctx = trace.context(ctx)
		defer trace.close()
	}

	terminal := false
	executionID := ""
	defer func() {
		if recovered := recover(); recovered != nil {
			trace.noteTerminal("failed", "panic")
			r.log.Error("agent: execution panic", "session", sessionID, "panic", recovered,
				"stack", string(debug.Stack()))
			if !terminal && executionID != "" {
				persist, cancel := persistContext(ctx)
				if messageID, text, ok := r.Streaming(sessionID); ok {
					_ = r.completeMessage(persist, sessionID, messageID, text, nil, nil)
				}
				// A panic can leave a call without its terminal fact. Close
				// those calls before the execution, so nothing stays open.
				if open, err := r.store.OpenToolCalls(persist, sessionID); err == nil {
					for _, call := range open {
						_, _ = r.appendStoreTraced(persist, sessionID, appendBatch, eventInput(protocol.EventToolFailed,
							&protocol.ToolFailedData{
								ToolCallID: call.ToolCallID,
								Tool:       call.Tool,
								Error: protocol.ToolErrorData{
									Type:    "internal_error",
									Message: "The tool call failed because of an internal error.",
								},
								Content: []protocol.ToolContentPart{{Type: "text",
									Text: "The tool call failed because of an internal error."}},
							}))
					}
				}
				if execution.itemID != "" {
					inputs := []state.EventInput{
						eventInput(protocol.EventInboxReset, &protocol.InboxResetData{ItemID: execution.itemID}),
						eventInput(protocol.EventExecutionFailed, &protocol.ExecutionFailedData{
							Code: "panic", Message: "internal error",
						}),
					}
					if paused, ok := r.pauseOnError(persist, sessionID); ok {
						inputs = append(inputs, paused)
					}
					_, _ = r.appendStoreTraced(persist, sessionID, appendReleasingBatch, inputs...)
				} else {
					inputs := []state.EventInput{
						eventInput(protocol.EventExecutionFailed, &protocol.ExecutionFailedData{
							Code: "panic", Message: "internal error",
						}),
					}
					if paused, ok := r.pauseOnError(persist, sessionID); ok {
						inputs = append(inputs, paused)
					}
					_, _ = r.appendStoreTraced(persist, sessionID, appendReleasingBatch, inputs...)
				}
				cancel()
			}
		}
		r.clearStreaming(sessionID)
	}()

	// Pure manual compaction controls run without opening an execution row or
	// execution claim. Only leftover turn work or a move control needs an actor
	// execution below, so clients waiting on execution status never mistake a
	// compaction-only actor's close for a turn's outcome.
	if !execution.recovering {
		// The pre-flight reads must not inherit the execution's cancellation.
		// A parent interrupt that lands before the actor's first instruction
		// would otherwise make these queries fail, the inbox look empty, and
		// the actor exit without a terminal fact or queue pause; the scheduler
		// would then restart the session with a fresh context and lose the
		// interrupt. Reading through an uncancelable context lets a canceled
		// actor with turn work still open the claim and close interrupted
		// below instead of treating cancellation as an empty inbox.
		canceledPreflight := false
		for {
			handled, controlErr := r.applyPendingCompactionControl(ctx, sessionID, workspaceID, nil)
			if controlErr != nil {
				if ctx.Err() != nil {
					canceledPreflight = true
					break
				}
				r.log.Error("agent: idle manual compaction failed", "session", sessionID, "error", controlErr)
				return false
			}
			if !handled {
				break
			}
		}
		readCtx, cancelRead := persistContext(ctx)
		hasTurn := false
		if !r.store.InboxPaused(readCtx, sessionID) {
			if items, listErr := r.store.ListPendingItems(readCtx, sessionID); listErr == nil {
				for i := range items {
					if !r.locked(sessionID, items[i].ID) {
						hasTurn = true
						break
					}
				}
			}
		}
		movePending := r.store.HasSessionMoveControl(readCtx, sessionID)
		cancelRead()
		if canceledPreflight && !hasTurn {
			// Cancellation before a turn began: a compaction-only actor leaves
			// the queue paused and opens no execution record.
			return true
		}
		if !hasTurn && !movePending {
			return false
		}
	}

	// Write-ahead claim: the durable claim commits in the same transaction as
	// execution.started. A claim left without a terminal release after process
	// death is the recovery signal on the next start. A recovery actor also
	// records the durable restart prompt in that batch so the model sees it
	// after the crashed turn's completed messages and tool results.
	startInputs := []state.EventInput{
		eventInput(protocol.EventExecutionStarted,
			&protocol.ExecutionStartedData{Model: r.opts.Model, ConfigRevision: r.configRevision(ctx, workspaceID)}),
	}
	if execution.recovering {
		startInputs = append(startInputs, eventInput(protocol.EventMessageCreated, &protocol.MessageCreatedData{
			MessageID: protocol.NewID(protocol.PrefixMessage),
			Role:      protocol.MessageRoleUser,
			Text:      ContinueAfterServerRestart,
			Notice:    protocol.MessageNoticeRestart,
		}))
	}
	persistCtx, cancelStart := persistContext(ctx)
	started, err := r.appendStoreTraced(persistCtx, sessionID, appendClaimedBatch, startInputs...)
	cancelStart()
	if err != nil {
		r.log.Error("agent: open execution", "session", sessionID, "error", err)
		return false
	}
	executionID = started[0].ID
	execution.setExecutionID(executionID)
	trace.setExecutionID(executionID)

	first := true
	for {
		if ctx.Err() != nil {
			r.closeInterrupted(ctx, sessionID, execution.interruptReason(), "")
			terminal = true
			return true
		}
		if handled, controlErr := r.applyPendingCompactionControl(ctx, sessionID, workspaceID, execution); controlErr != nil {
			if ctx.Err() != nil {
				r.closeInterrupted(ctx, sessionID, execution.interruptReason(), "")
				terminal = true
				return true
			}
			r.finishFailed(ctx, sessionID, executionID, "internal_error", "cannot run manual compaction")
			return false
		} else if handled {
			continue
		}
		trace.beginInbox(ctx)
		var item *state.InboxItem
		if first {
			// The scheduler checked the queue before the actor started, but a
			// pause or an edit lock can land in between: deliver nothing they
			// hold back, and let the scheduler wake the session again later.
			paused := r.store.InboxPaused(ctx, sessionID)
			items, listErr := r.store.ListPendingItems(ctx, sessionID)
			if listErr != nil {
				if ctx.Err() != nil {
					r.closeInterrupted(ctx, sessionID, execution.interruptReason(), "")
					terminal = true
					return true
				}
				r.log.Error("agent: read inbox", "session", sessionID, "error", listErr)
				r.finishFailed(ctx, sessionID, executionID, "internal_error", "cannot read the session inbox")
				return false
			}
			for i := range items {
				if paused || r.locked(sessionID, items[i].ID) {
					continue
				}
				item = &items[i]
				break
			}
			if item == nil {
				if _, moveErr := r.applyPendingMove(ctx, sessionID); moveErr != nil {
					r.log.Warn("agent: apply pending move before closing empty execution", "session", sessionID, "error", moveErr)
				}
				if !execution.recovering {
					break
				}
				if paused || ctx.Err() != nil {
					// The queue paused between scheduler admission and actor
					// start: keep the claim by closing this attempt as shutdown.
					r.closeInterrupted(ctx, sessionID, protocol.InterruptReasonShutdown, "")
					terminal = true
					return true
				}
				trace.endInbox("succeeded")
				// The crashed turn's inbox item may already be consumed (or its
				// remaining items edit-locked): continue from the durable message
				// tail and the restart prompt without inventing or re-delivering
				// an inbox item. A new execution has its own single terminal.
				turnErr := r.runTurn(ctx, sessionID, workspaceID, execution, TurnRequest{
					SessionID: sessionID, WorkspaceID: workspaceID,
				}, nil)
				if turnErr != nil {
					var failure *turnFailure
					if errors.As(turnErr, &failure) && ctx.Err() == nil {
						inputs := []state.EventInput{
							eventInput(protocol.EventExecutionFailed, &protocol.ExecutionFailedData{
								Code: failure.code, Message: failure.message,
							}),
						}
						if held, ok := r.pauseOnError(ctx, sessionID); ok {
							inputs = append(inputs, held)
						}
						_, _ = r.appendTerminalEvents(ctx, sessionID, true, inputs...)
						terminal = true
						return false
					}
					reason := execution.interruptReason()
					if errors.Is(turnErr, errInactivity) {
						reason = protocol.InterruptReasonInactivity
					}
					r.closeInterrupted(ctx, sessionID, reason, "")
					terminal = true
					return true
				}
				break
			}
		} else {
			picked, pickErr := r.store.NextPendingSteer(ctx, sessionID)
			if errors.Is(pickErr, state.ErrNotFound) {
				break
			}
			if pickErr != nil {
				if ctx.Err() != nil {
					r.closeInterrupted(ctx, sessionID, execution.interruptReason(), "")
					terminal = true
					return true
				}
				r.log.Error("agent: read inbox", "session", sessionID, "error", pickErr)
				r.finishFailed(ctx, sessionID, executionID, "internal_error", "cannot read the session inbox")
				return false
			}
			item = picked
		}
		first = false

		execution.itemID = item.ID
		turnRequest := TurnRequest{
			SessionID:   sessionID,
			WorkspaceID: workspaceID,
			ItemID:      item.ID,
			SourceType:  item.SourceType,
			SourceID:    item.SourceID,
		}
		trace.endInbox("succeeded")
		turnContext, contextErr := r.resolveTurnContext(ctx, turnRequest)
		var turnErr error
		model := ""
		if contextErr != nil {
			turnErr = contextErr
		} else {
			model = turnContext.Model
		}
		// The delivery records the exact selection resolved for the turn's
		// first step, so a restart and every client can tell which model started
		// it. Later steps re-resolve their own context without re-delivering.
		if _, err := r.appendEvents(ctx, sessionID, eventInput(protocol.EventInboxDelivered,
			&protocol.InboxDeliveredData{
				ItemID: item.ID, ExecutionID: executionID,
				ConfigRevision: r.configRevision(ctx, workspaceID),
				Model:          model,
			})); err != nil {
			r.log.Error("agent: mark inbox delivery", "session", sessionID, "item", item.ID, "error", err)
			r.finishFailed(ctx, sessionID, executionID, "internal_error", "cannot record the inbox delivery")
			return false
		}
		if contextErr == nil {
			turnErr = r.runTurn(ctx, sessionID, workspaceID, execution, turnRequest, turnContext)
		}
		execution.itemID = ""
		if turnErr == nil {
			if _, err := r.appendEvents(ctx, sessionID, eventInput(protocol.EventInboxConsumed,
				&protocol.InboxConsumedData{ItemID: item.ID})); err != nil {
				r.log.Error("agent: consume inbox item", "session", sessionID, "item", item.ID, "error", err)
				r.finishFailed(ctx, sessionID, executionID, "internal_error", "cannot record the inbox consumption")
				return false
			}
			continue
		}

		var failure *turnFailure
		if errors.As(turnErr, &failure) && ctx.Err() == nil {
			inputs := []state.EventInput{
				eventInput(protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: item.ID}),
				eventInput(protocol.EventExecutionFailed, &protocol.ExecutionFailedData{
					Code: failure.code, Message: failure.message,
				}),
			}
			// A failed turn holds the queue when work is still queued.
			if paused, ok := r.pauseOnError(ctx, sessionID); ok {
				inputs = append(inputs, paused)
			}
			if _, err := r.appendTerminalEvents(ctx, sessionID, true, inputs...); err != nil {
				r.log.Error("agent: close failed execution", "session", sessionID, "error", err)
			}
			terminal = true
			return false
		}

		reason := execution.interruptReason()
		if errors.Is(turnErr, errInactivity) {
			reason = protocol.InterruptReasonInactivity
		}
		// The interrupted item returns to the inbox for a later resume; the
		// session pauses so the interrupt does not immediately restart it.
		r.closeInterrupted(ctx, sessionID, reason, item.ID)
		terminal = true
		return true
	}

	if _, err := r.appendTerminalEvents(ctx, sessionID, true,
		eventInput(protocol.EventExecutionSucceeded, &protocol.ExecutionSucceededData{})); err != nil {
		r.log.Error("agent: close execution", "session", sessionID, "error", err)
	} else {
		execution.succeeded = true
	}
	terminal = true
	return false
}

// closeInterrupted flushes the terminal fact of a stopped execution and, when
// a turn was in progress, returns its item to the inbox. A user stop also
// holds the queue: queued work waits until the queue resumes, instead of
// firing into a turn the user just stopped. An empty inbox is left alone —
// the pause exists to protect queued work. Deliberate stops (and every reason
// except shutdown) release the execution claim; shutdown keeps it so the next
// server start resumes the turn. The read uses a fresh context: the
// execution's own may already be canceled, and the stop is exactly the moment
// the queue must still be readable.
func (r *Runtime) closeInterrupted(ctx context.Context, sessionID string, reason protocol.InterruptReason, itemID string) {
	traceFromContext(ctx).noteInterrupt(string(reason))
	inputs := make([]state.EventInput, 0, 3)
	if itemID != "" {
		inputs = append(inputs, eventInput(protocol.EventInboxReset, &protocol.InboxResetData{ItemID: itemID}))
	}
	inputs = append(inputs, eventInput(protocol.EventExecutionInterrupted,
		&protocol.ExecutionInterruptedData{Reason: reason}))
	if reason == protocol.InterruptReasonUser {
		holdCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		holds := r.queueHoldsWork(holdCtx, sessionID)
		cancel()
		if holds {
			inputs = append(inputs, eventInput(protocol.EventInboxPaused,
				&protocol.InboxPausedData{Reason: protocol.InboxPauseStopped}))
		}
	}
	releaseClaim := reason != protocol.InterruptReasonShutdown
	if _, err := r.appendTerminalEvents(ctx, sessionID, releaseClaim, inputs...); err != nil {
		r.log.Error("agent: close interrupted execution", "session", sessionID, "error", err)
	}
}

// queueHoldsWork reports whether the session's inbox still has pending or
// delivering items.
func (r *Runtime) queueHoldsWork(ctx context.Context, sessionID string) bool {
	items, err := r.store.ListInbox(ctx, sessionID)
	return err == nil && len(items) > 0
}

// finishFailed closes an execution that could not continue. It is used when
// no turn is in progress.
func (r *Runtime) finishFailed(ctx context.Context, sessionID, executionID, code, message string) {
	trace := traceFromContext(ctx)
	trace.endInbox("failed")
	persist, cancel := persistContext(ctx)
	defer cancel()
	inputs := []state.EventInput{
		eventInput(protocol.EventExecutionFailed, &protocol.ExecutionFailedData{Code: code, Message: message}),
	}
	// A failed turn holds the queue when work is still queued, so the next
	// item does not fire into the same failure until the queue resumes.
	if paused, ok := r.pauseOnError(persist, sessionID); ok {
		inputs = append(inputs, paused)
	}
	_, appendErr := r.appendStoreTraced(persist, sessionID, appendReleasingBatch, inputs...)
	if appendErr == nil {
		trace.setOutcomeFields("failed", code)
	} else {
		r.log.Error("agent: close failed execution", "session", sessionID, "execution", executionID, "error", appendErr)
	}
}

// pinTurnContext copies a resolved step context onto the active execution.
// Only the execution goroutine touches these fields, and runStep reads them
// unchanged across every retry attempt of one step.
func pinTurnContext(execution *activeExecution, turnContext *TurnContext) {
	execution.system = turnContext.System
	execution.agentID = turnContext.AgentID
	execution.model = turnContext.Model
	execution.contextWindow = turnContext.ContextWindow
	execution.outputLimit = turnContext.OutputLimit
	execution.skills = turnContext.Skills
	execution.profile = toolProfile{allow: turnContext.Tools, deny: turnContext.DenyTools}
	execution.agentRules = turnContext.AgentRules
}

func (r *Runtime) appendTerminalEvents(ctx context.Context, sessionID string, releaseClaim bool, inputs ...state.EventInput) ([]state.Event, error) {
	if r.opts.Telemetry != nil {
		trace := traceFromContext(ctx)
		for i := range inputs {
			switch inputs[i].Type {
			case protocol.EventExecutionSucceeded:
				trace.endInbox("succeeded")
			case protocol.EventExecutionFailed:
				trace.endInbox("failed")
			case protocol.EventExecutionInterrupted:
				trace.endInbox("interrupted")
			}
		}
	}
	persist, cancel := persistContext(ctx)
	defer cancel()
	var (
		events []state.Event
		err    error
	)
	if releaseClaim {
		events, err = r.appendStoreTraced(persist, sessionID, appendReleasingBatch, inputs...)
	} else {
		events, err = r.appendStoreTraced(persist, sessionID, appendBatch, inputs...)
	}
	// Record execution outcome on root trace only after the durable terminal
	// event transaction commits successfully. If persistence fails, trace.close
	// falls back to failed rather than falsely reporting succeeded.
	if err == nil && r.opts.Telemetry != nil {
		trace := traceFromContext(ctx)
		for i := range inputs {
			switch inputs[i].Type {
			case protocol.EventExecutionSucceeded:
				trace.setOutcomeFields("succeeded", "")
			case protocol.EventExecutionFailed:
				code := ""
				var failed protocol.ExecutionFailedData
				if json.Unmarshal(inputs[i].Data, &failed) == nil {
					code = failed.Code
				}
				trace.setOutcomeFields("failed", code)
			case protocol.EventExecutionInterrupted:
				trace.setOutcomeFields("interrupted", "")
			}
		}
	}
	return events, err
}

// resolveTurnContext resolves the agent profile and system prefix for one step.
// A failure is classified before the caller opens a step, so an unopened step
// never leaves a snapshot, message, or tool call behind.
func (r *Runtime) resolveTurnContext(ctx context.Context, turn TurnRequest) (*TurnContext, error) {
	if r.opts.Telemetry == nil || contextBuildActive(ctx) {
		return r.resolveTurnContextInner(ctx, turn)
	}
	return r.resolveTurnContextTraced(ctx, turn)
}

func (r *Runtime) resolveTurnContextTraced(ctx context.Context, turn TurnRequest) (_ *TurnContext, retErr error) {
	cctx, h := startContextSpanTrace(r.opts.Telemetry, ctx)
	defer func() {
		if p := recover(); p != nil {
			h.end("failed")
			panic(p)
		}
		h.end(outcomeFromError(cctx, retErr))
	}()
	return r.resolveTurnContextInner(cctx, turn)
}

func (r *Runtime) resolveTurnContextInner(ctx context.Context, turn TurnRequest) (*TurnContext, error) {
	if r.opts.SystemPrompt == nil {
		return &TurnContext{}, nil
	}
	resolved, err := r.opts.SystemPrompt(ctx, turn)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errInterrupted
		}
		var failure *turnFailure
		if errors.As(err, &failure) {
			return nil, failure
		}
		var coded interface {
			FailureCode() string
			FailureMessage() string
		}
		if errors.As(err, &coded) {
			return nil, &turnFailure{code: coded.FailureCode(), message: coded.FailureMessage()}
		}
		r.log.Error("agent: resolve the turn context", "session", turn.SessionID, "error", err)
		return nil, &turnFailure{code: "internal_error", message: "cannot prepare the session context"}
	}
	if resolved == nil {
		return &TurnContext{}, nil
	}
	return resolved, nil
}

// appendEvents records durable events with a context that survives the
// execution's cancellation, so an interrupt or shutdown can still flush.
func (r *Runtime) appendEvents(ctx context.Context, sessionID string, inputs ...state.EventInput) ([]state.Event, error) {
	persist, cancel := persistContext(ctx)
	defer cancel()
	return r.appendStoreTraced(persist, sessionID, appendBatch, inputs...)
}

// runTurn handles the model loop for one admitted item. It runs steps until
// a clean final answer arrives, recovering bounded output-length cuts and
// empty completions via durable continuation notices before failing explicitly.
//
// Every step re-resolves its context from turn (reusing firstContext for the
// turn's first step, which execute already resolved and recorded on
// inbox.delivered) and rebuilds its request from the durable projection. The
// previous step has already ended by the next iteration, so a resolution
// failure returns before step.started and takes the caller's existing failure
// or interrupt path. A step's assistant message and tool results are durable
// before the next step opens, so the rebuild is exact; configuration, session
// agent/model, instruction, tool, permission, and skill edits apply to the next
// step, and a compaction that lands mid-turn applies to every later step.
func (r *Runtime) runTurn(ctx context.Context, sessionID, workspaceID string, execution *activeExecution,
	turn TurnRequest, firstContext *TurnContext) error {
	r.ensureExecutionTreePos(ctx, sessionID, execution)
	isAutomation := turn.SourceType == state.InboxSourceAutomation
	meta := &turnAdmissionMeta{
		wsID:    workspaceID,
		wsLimit: r.opts.ExecutionsProvider,
	}
	if r.opts.ExecutionsProviderForWorkspace != nil {
		if v := r.opts.ExecutionsProviderForWorkspace(ctx, workspaceID); v > 0 {
			meta.wsLimit = v
		}
	}
	switch {
	case execution.sessionDepth.Load() > 0:
		// Delegated subagent work (any depth > 0) is strict and fair-queued in
		// its direct parent session's pool (ZCode sessionSubagents(parentId)).
		meta.class = admissionStrict
		parent := execution.parentID
		if parent == "" {
			parent = sessionID
		}
		meta.runID = subagentPoolRunPrefix + parent
	case isAutomation:
		// Scheduled automation runs queue strictly; round-robin key is the
		// concrete automation run ID so runs fair-share with other runs/pools.
		meta.class = admissionStrict
		meta.runID = turn.SourceID
		if meta.runID == "" {
			meta.runID = "automation:" + sessionID
		}
	case r.opts.Headless:
		// Headless (`artemisd run`) turns are non-interactive: strict admission.
		meta.class = admissionStrict
		meta.runID = "headless:" + sessionID
	default:
		// Interactive root main-agent turns: ZCode observer (never queued on
		// first send, counted in inFlight, shared cooldown on retries).
		meta.class = admissionObserver
		meta.runID = observerRunID
	}

	budgetLimits := r.budgetLimitsForTurn(isAutomation)
	meta.budget = r.attachTreeBudget(execution.rootSessionID, budgetLimits)
	defer r.detachTreeBudget(execution.rootSessionID, meta.budget)
	tb := meta.budget
	ctx = withTurnAdmissionMeta(ctx, meta)

	lengthContinuations := 0
	emptyContinuations := 0
	guard := newTurnHarnessGuard(r.opts.Harness)
	for {
		applied, moveErr := r.applyPendingMove(ctx, sessionID)
		if moveErr != nil {
			if ctx.Err() != nil {
				return errInterrupted
			}
			return &turnFailure{code: "move_failed", message: "cannot move the session directory"}
		}
		if applied {
			// A move control that predated the turn also supersedes the context
			// execute resolved before inbox.delivered for step 1.
			firstContext = nil
		}
		turnContext := firstContext
		firstContext = nil
		if turnContext == nil {
			resolved, err := r.resolveTurnContext(ctx, turn)
			if err != nil {
				return err
			}
			turnContext = resolved
		}
		pinTurnContext(execution, turnContext)
		if handled, controlErr := r.applyPendingCompactionControl(ctx, sessionID, workspaceID, execution); controlErr != nil {
			if ctx.Err() != nil {
				return errInterrupted
			}
			return &turnFailure{code: "internal_error", message: "cannot run manual compaction"}
		} else if handled {
			firstContext = nil
			continue
		}
		execution.automationTurn = turn.SourceType == state.InboxSourceAutomation
		execution.automationID = automationIDFromSource(turn.SourceType, turn.SourceID)

		// Hard budget step check runs BEFORE runStep persists step.started, so a
		// step-budget trip never leaves an unclosed durable step.started behind.
		if tb != nil {
			if err := tb.preStep(ctx, time.Now()); err != nil {
				return err
			}
		}
		execution.maxStepsFinal = r.opts.Harness.MaxSteps > 0 && execution.step+1 >= int64(r.opts.Harness.MaxSteps)
		step, err := r.runStep(ctx, sessionID, workspaceID, turn, execution)
		// Normal and error returns clear the live stream before the step boundary.
		// A panic skips this call so execute can recover the partial message.
		r.clearStreaming(sessionID)
		// runStep joins every tool it started before returning, so the end
		// snapshot and step.ended wrap the whole step's tool side effects. Move
		// controls apply only after that boundary, before the next step's
		// context resolution and provider request.
		r.endStep(ctx, sessionID, execution)
		if _, moveErr := r.applyPendingMove(ctx, sessionID); moveErr != nil && err == nil {
			if ctx.Err() != nil {
				return errInterrupted
			}
			return &turnFailure{code: "move_failed", message: "cannot move the session directory"}
		}
		if err != nil {
			return err
		}
		if tb != nil && ctx.Err() == nil {
			// Usage from this step's physical streams (and concurrent tree
			// branches) is already charged; fail explicitly if budget tripped.
			if reason := tb.exceededReason(time.Now()); reason != "" {
				return tb.newTurnFailure(reason)
			}
		}
		guardReminder := guard.observeStep(execution, step.outcomes)
		if execution.maxStepsFinal {
			// Final step of a MaxSteps-bounded turn: never pretend normal task
			// success, and never continue another step past the cap.
			return &turnFailure{code: "step_limit", message: fmt.Sprintf(
				"maximum agent steps reached (%d); tools disabled for final summary", r.opts.Harness.MaxSteps)}
		}
		// A step with tool calls runs another step now that every call is
		// terminal. An ordinary failed call is fed back as its tool result;
		// a control decline returns errInterrupted above and never loops.
		if len(step.calls) > 0 {
			if guardReminder != "" {
				if err := r.persistTurnNudge(ctx, sessionID, guardReminder, "Model anomaly and progress reminder"); err != nil {
					return &turnFailure{code: "internal_error", message: "cannot persist guardrail reminder"}
				}
			}
			continue
		}

		// No tool calls: never silently mark a truncated, filtered, or empty
		// completion as a clean finished answer.
		switch step.finishReason {
		case "content_filter":
			return &turnFailure{code: "content_filtered", message: "provider filtered the model output before completion"}
		case "length", "max_tokens":
			if lengthContinuations >= maxOutputLengthContinuations {
				return &turnFailure{code: "output_token_limit", message: "model reached the output token limit repeatedly without finishing"}
			}
			lengthContinuations++
			if err := r.persistTurnNudge(ctx, sessionID, outputLimitContinuationPrompt, "Output token limit continuation"); err != nil {
				return &turnFailure{code: "internal_error", message: "cannot persist output-limit continuation prompt"}
			}
			continue
		}
		if strings.TrimSpace(step.text) == "" {
			if emptyContinuations >= maxEmptyTurnContinuations {
				return &turnFailure{code: "empty_completion", message: "model returned no answer text and no tool calls repeatedly"}
			}
			emptyContinuations++
			if err := r.persistTurnNudge(ctx, sessionID, emptyCompletionNudgePrompt, "Empty response nudge"); err != nil {
				return &turnFailure{code: "internal_error", message: "cannot persist empty-response nudge"}
			}
			continue
		}
		// Clean, non-empty, unfiltered completion. Apply delivery gates before
		// accepting finish (P1-2): post-edit verification reminder (at most
		// MaxVerifyNudges per execution) and optional Stop Hooks.
		if optBool(r.opts.Harness.VerifyEditGuard, true) && execution.editedUnverified &&
			execution.verifyNudges < maxVerifyNudges(r.opts.Harness) && canProfileVerifyShell(execution) {
			execution.verifyNudges++
			execution.editedUnverified = false
			if err := r.persistTurnNudge(ctx, sessionID, verifyAfterEditPrompt, "Post-edit verification reminder"); err != nil {
				return &turnFailure{code: "internal_error", message: "cannot persist verification reminder"}
			}
			continue
		}
		if guard.stopHookContinuations < maxStopHookContinuations(r.opts.Harness) && r.hasAnyStopHooks(execution) {
			feedback, cont := r.runStopHooksOnce(ctx, sessionID, workspaceID, execution)
			if ctx.Err() != nil {
				return errInterrupted
			}
			if cont {
				if feedback == "" {
					feedback = continuationPrompt
				}
				guard.stopHookContinuations++
				if err := r.persistTurnNudge(ctx, sessionID, feedback, "Stop hook continuation"); err != nil {
					return &turnFailure{code: "internal_error", message: "cannot persist stop-hook feedback"}
				}
				continue
			}
		}
		return nil
	}
}

// hasAnyStopHooks reports whether an in-process session.stop hook or external
// command Stop Hooks are configured for this execution.
func (r *Runtime) hasAnyStopHooks(execution *activeExecution) bool {
	if len(r.opts.Harness.StopHooks) > 0 {
		return true
	}
	if r.opts.Hooks == nil {
		return false
	}
	model := execution.model
	if model == "" {
		model = r.opts.Model
	}
	ref := modelRef(model)
	return r.opts.Hooks.Has(hook.DomainSession, hook.HookStop, ref.ProviderID)
}

// runStopHooksOnce triggers in-process session.stop hooks and, when they do
// not request continuation, configured external command Stop Hooks. Returns
// (feedback, shouldContinue).
func (r *Runtime) runStopHooksOnce(ctx context.Context, sessionID, workspaceID string, execution *activeExecution) (string, bool) {
	if r.opts.Hooks != nil {
		model := execution.model
		if model == "" {
			model = r.opts.Model
		}
		ref := modelRef(model)
		if r.opts.Hooks.Has(hook.DomainSession, hook.HookStop, ref.ProviderID) {
			event := &hook.SessionStop{
				SessionID: sessionID,
				Agent:     executionAgentID(execution),
				Model:     ref,
			}
			r.opts.Hooks.TriggerSessionStop(event)
			if event.Continue != nil && strings.TrimSpace(*event.Continue) != "" {
				return strings.TrimSpace(*event.Continue), true
			}
		}
	}
	if len(r.opts.Harness.StopHooks) > 0 {
		feedback, failed := r.runExternalStopHooks(ctx, sessionID, workspaceID, execution, r.opts.Harness.StopHooks)
		if failed {
			return feedback, true
		}
	}
	return "", false
}

// persistTurnNudge writes a runtime continuation reminder as a durable user
// message with the synthetic notice marker. Because it is a durable event, the
// next providerRequest rebuild and any restart recovery both retain it and
// keep assistant/tool/user alternation well formed.
func (r *Runtime) persistTurnNudge(ctx context.Context, sessionID, text, description string) error {
	_, err := r.appendEvents(ctx, sessionID, eventInput(protocol.EventMessageCreated, &protocol.MessageCreatedData{
		MessageID:   protocol.NewID(protocol.PrefixMessage),
		Role:        protocol.MessageRoleUser,
		Text:        text,
		Notice:      protocol.MessageNoticeSynthetic,
		Description: description,
	}))
	return err
}

// stepResult is one completed step: the tool calls the model emitted and has
// already executed to a terminal fact, plus the assistant text and finish reason.
type stepResult struct {
	calls        []provider.ToolCall
	text         string
	finishReason string
	outcomes     []toolCallOutcome
}

// maxHookDelayMs is the largest millisecond delay representable as a positive
// time.Duration; a larger retry-hook delay falls back to the computed delay.
const maxHookDelayMs = float64(9_223_372_036_854)

// runStep performs one model request and records its durable message
// boundaries. Tool calls start executing concurrently as soon as their
// tool.called fact is durable, before the provider stream finishes. The step
// ends only after the provider stream and every started tool have finished and
// written their terminal facts; the caller records step.ended.
func (r *Runtime) runStep(ctx context.Context, sessionID, workspaceID string, turn TurnRequest, execution *activeExecution) (_ *stepResult, retErr error) {
	// Auto compaction runs before step.started opens an assistant message and
	// snapshot: the boundary is clean and the request rebuilds from the durable
	// checkpoint. An unknown context window skips auto and only overflow fires.
	target := r.compactionTargetFor(ctx, sessionID, workspaceID, execution)
	request, _, compactErr := r.compactAndRebuild(ctx, target, protocol.CompactionTriggerAuto)
	var err error
	if ctx.Err() != nil {
		return nil, errInterrupted
	}
	if compactErr == nil {
		resolved, resolveErr := r.resolveTurnContext(ctx, turn)
		if resolveErr != nil {
			return nil, resolveErr
		}
		if resolved != nil {
			pinTurnContext(execution, resolved)
		}
	} else if !errors.Is(compactErr, errCompactionSkipped) && !errors.Is(compactErr, ErrNothingToCompact) {
		if errors.Is(compactErr, errConversationRebuild) {
			return nil, &turnFailure{code: "internal_error", message: "cannot read the conversation"}
		}
		r.log.Error("agent: compact at the context ceiling", "session", sessionID, "error", compactErr)
		return nil, &turnFailure{code: "compaction_failed", message: "cannot compact the conversation"}
	}
	if request == nil {
		// Fallback only when compactAndRebuild did not hand back a reusable
		// request (non-nil request is already provided on success, routine
		// skip, and nothing-to-compact paths).
		var loadErr error
		request, _, loadErr = r.providerRequest(ctx, sessionID)
		if loadErr != nil {
			if ctx.Err() != nil {
				return nil, errInterrupted
			}
			return nil, &turnFailure{code: "internal_error", message: "cannot read the conversation"}
		}
	}
	execution.step++
	step := execution.step
	messageID := protocol.NewID(protocol.PrefixMessage)
	// The start snapshot is taken before the model request to pin the baseline
	// the model saw for change diffs. A session without snapshots records the
	// step without IDs and never fails on it.
	execution.stepStart = r.captureStep(ctx, sessionID)
	started := &protocol.StepStartedData{Step: step, MessageID: messageID}
	if execution.stepStart != nil {
		started.SnapshotID = execution.stepStart.ID
		started.SnapshotTreeID = execution.stepStart.TreeID
	}
	if _, err := r.appendEvents(ctx, sessionID,
		eventInput(protocol.EventStepStarted, started),
		eventInput(protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID, Step: step}),
	); err != nil {
		r.log.Error("agent: open step", "session", sessionID, "step", step, "error", err)
		return nil, &turnFailure{code: "internal_error", message: "cannot record the step"}
	}
	execution.stepOpen = true
	r.setStreaming(sessionID, messageID, "")

	var text strings.Builder
	var usage *protocol.UsageData
	var rawUsage *provider.Usage
	var calls []provider.ToolCall
	var reasoning reasoningTrace
	finishReason := ""
	reminder := r.todoReminder(ctx, sessionID)
	var (
		callSpan *telemetry.Span
		mcs      *modelCallStats
		callCtx  = ctx
	)
	if r.opts.Telemetry != nil {
		spanModel := execution.model
		if spanModel == "" {
			spanModel = r.opts.Model
		}
		callCtx, callSpan = r.opts.Telemetry.StartSpan(ctx, spanModelCall,
			telemetry.Str("artemis.model_role", "primary"),
			telemetry.Str("gen_ai.operation.name", "chat"),
			telemetry.Str("gen_ai.request.model", spanModel),
			telemetry.Int("artemis.step", step),
		)
		mcs = &modelCallStats{role: "primary", span: callSpan}
		callCtx = withModelCallStats(callCtx, mcs)
		defer func() {
			if p := recover(); p != nil {
				if r.opts.Telemetry != nil && callSpan != nil {
					r.opts.Telemetry.ObserveModelCallAttempts("primary", mcs.attempts)
					callSpan.End("failed", modelCallAttrs(mcs, "failed", "internal_error")...)
				}
				panic(p)
			}
			if r.opts.Telemetry == nil || callSpan == nil {
				return
			}
			outcome := outcomeFromError(callCtx, retErr)
			r.opts.Telemetry.ObserveModelCallAttempts("primary", mcs.attempts)
			callSpan.End(outcome, modelCallAttrs(mcs, outcome, streamErrorCode(retErr))...)
		}()
	}

	attempts := 0
	nextCause := "initial"
	repetitionResends := 0
	overflowCompacted := false
	var stepOutcomes []toolCallOutcome
	for {
		attempt := request
		if reminder != "" {
			// The reminder is transient: it rides this request only and is
			// rebuilt from the durable projection for the next one. It is
			// appended at the tail, never into a system prefix.
			attempt = append(append([]provider.Message(nil), request...),
				provider.Message{Role: provider.RoleUser, Text: reminder})
		}

		model := execution.model
		if model == "" {
			model = r.opts.Model
		}
		outgoing := provider.Request{
			Model:       model,
			WorkspaceID: workspaceID,
			System:      execution.system,
			Messages:    attempt,
			Tools: r.toolDefinitionsFor(ctx, execution.profile, workspaceID, executionAgentID(execution),
				execution.agentRules, execution.automationTurn, execution.automationID),
			MaxOutputTokens: r.outputBudget(execution, attempt),
			// Reasoning/thinking parameters belong to the selected model's
			// variant, which the provider registry applies from Model's
			// #variant suffix. Keeping per-request options zero-valued lets
			// that one variant drive the pair, while request hooks can still
			// add explicit overrides below.
			Options: provider.RequestOptions{},
		}
		r.applySessionContextHook(sessionID, execution, &outgoing)
		r.applyModelRequestHook(sessionID, executionAgentID(execution), hook.RequestKindPrimary, &outgoing)
		if execution.maxStepsFinal {
			// Keep Tools byte-identical for cache prefix; only forbid calls and
			// append OpenCode's closing prompt (P1-1 #5).
			outgoing.Options.ToolChoice = "none"
			outgoing.Messages = append(append([]provider.Message(nil), outgoing.Messages...),
				provider.Message{Role: provider.RoleAssistant, Text: maxStepsPrompt})
		}
		attemptTools := newStepTools(ctx, r, sessionID, workspaceID, execution)
		err = func() error {
			// Deferred stop runs last so cleanup join happens after the physical
			// model attempt span and model phase have ended. Deferred stop
			// cancels nothing that already finished on the normal path (wait
			// joined first); on any error it interrupts unfinished tools and
			// joins every started goroutine before the caller classifies the
			// error, compacts, or closes the message.
			defer attemptTools.stop()

			streamErr := func() (attemptErr error) {
				if r.opts.Telemetry == nil {
					stream, sErr := r.providerStream(attemptTools.ctx, sessionID, executionAgentID(execution), hook.RequestKindPrimary, outgoing)
					if sErr == nil {
						sErr = r.readStream(attemptTools.ctx, sessionID, workspaceID, messageID, stream, &text, &rawUsage, &calls, &reasoning, &finishReason, attemptTools)
					}
					return sErr
				}
				trace := traceFromContext(attemptTools.ctx)
				if trace != nil {
					trace.pushPhase(phaseModel)
				}
				mcs.attempts++
				attemptIdx := mcs.attempts
				cause := nextCause
				// Keep attemptTools.ctx as the cancellation parent so tool
				// control declines (t.cancel()) still cancel the provider stream
				// identically to telemetry-off. ContextWithSpan only overlays the
				// model.call span value as logical parent of model.attempt.
				attemptBase := telemetry.ContextWithSpan(attemptTools.ctx, callSpan)
				attemptCtx, attemptSpan := r.opts.Telemetry.StartSpan(attemptBase, spanModelAttempt,
					telemetry.Str("artemis.model_role", "primary"),
					telemetry.Str("gen_ai.operation.name", "chat"),
					telemetry.Str("gen_ai.request.model", model),
					telemetry.Str("artemis.cause", cause),
					telemetry.Int("artemis.attempt_index", attemptIdx),
				)
				at := newAttemptTelemetry(attemptSpan.StartTime())
				attemptCtx = contextWithAttemptTelemetry(attemptCtx, at)
				normalReturn := false
				defer func() {
					if trace != nil {
						trace.popPhase(phaseModel)
					}
					outcome, code := "failed", "internal_error"
					if normalReturn {
						outcome = outcomeFromError(attemptTools.ctx, attemptErr)
						code = streamErrorCode(attemptErr)
					}
					finishAttemptSpan(r.opts.Telemetry, attemptSpan, "primary", outcome, code, at)
				}()
				stream, sErr := r.providerStream(attemptCtx, sessionID, executionAgentID(execution), hook.RequestKindPrimary, outgoing)
				if sErr == nil {
					sErr = r.readStream(attemptCtx, sessionID, workspaceID, messageID, stream, &text, &rawUsage, &calls, &reasoning, &finishReason, attemptTools)
				}
				attemptErr = sErr
				normalReturn = true
				return attemptErr
			}()
			if streamErr != nil {
				return streamErr
			}
			trace := traceFromContext(callCtx)
			if trace != nil && attemptTools.len() > 0 {
				trace.pushPhase(phaseTool)
			}
			waitErr := attemptTools.wait()
			if trace != nil && attemptTools.len() > 0 {
				trace.popPhase(phaseTool)
			}
			if waitErr != nil {
				return waitErr
			}
			return ctx.Err()
		}()
		if err == nil && !attemptTools.controlInterrupt() {
			usage = r.normalizeUsage(ctx, workspaceID, execution.model, rawUsage)
			stepOutcomes = attemptTools.outcomes()
			break
		}
		if attemptTools.controlInterrupt() {
			// V2 user declines (bare permission reject, bare question dismiss)
			// interrupt the assistant and execution through the existing
			// interrupt path instead of opening another model request. Tools
			// are already joined and terminal facts durable above.
			r.closeOpenMessage(ctx, sessionID, messageID, text.String(), r.normalizeUsage(ctx, workspaceID, execution.model, rawUsage), &reasoning)
			return nil, errInterrupted
		}

		// Once a call has started (or local tool bookkeeping failed), never
		// retry or compact the request: re-asking could execute accepted calls
		// twice. Unfinished tools are already stopped and joined above.
		var localFailure *turnFailure
		if errors.As(err, &localFailure) {
			r.closeOpenMessage(ctx, sessionID, messageID, text.String(), r.normalizeUsage(ctx, workspaceID, execution.model, rawUsage), &reasoning)
			if ctx.Err() != nil {
				return nil, errInterrupted
			}
			return nil, localFailure
		}

		kind, code, message := r.classify(ctx, err)

		// A pre-output overflow compacts and retries the same step once. After
		// any output, including reasoning, the partial message stands and the
		// failure is terminal: replaying it under a new summary would duplicate
		// tokens.
		if kind == failureTerminal && code == provider.CodeContextOverflow &&
			text.Len() == 0 && len(calls) == 0 && reasoning.length() == 0 && !overflowCompacted {
			overflowCompacted = true
			overflowTarget := r.compactionTargetFor(ctx, sessionID, workspaceID, execution)
			rebuilt, _, compactErr := r.compactAndRebuild(ctx, overflowTarget, protocol.CompactionTriggerOverflow)
			if ctx.Err() != nil {
				r.closeOpenMessage(ctx, sessionID, messageID, text.String(), r.normalizeUsage(ctx, workspaceID, execution.model, rawUsage), &reasoning)
				return nil, errInterrupted
			}
			if compactErr == nil {
				request = rebuilt
				text.Reset()
				rawUsage = nil
				usage = nil
				calls = nil
				reasoning = reasoningTrace{}
				nextCause = "overflow_compaction"
				continue
			}
			if errors.Is(compactErr, errConversationRebuild) {
				r.closeOpenMessage(ctx, sessionID, messageID, text.String(), r.normalizeUsage(ctx, workspaceID, execution.model, rawUsage), &reasoning)
				return nil, &turnFailure{code: "internal_error", message: "cannot read the conversation"}
			}
			if !errors.Is(compactErr, ErrNothingToCompact) && !errors.Is(compactErr, errCompactionSkipped) {
				r.log.Warn("agent: compact after context overflow", "session", sessionID, "error", compactErr)
			}
			// Fall through: a second overflow, or an unhelpful compaction,
			// fails the turn instead of looping.
		}

		// A stalled stream (inactivity timeout) with no started tools is a
		// retryable transport stall, not an immediate reason to pause the inbox
		// (P1-5). Once retries are exhausted it still closes as inactivity.
		canRetry := attempts < r.opts.MaxRetries
		recoveryPolicy := recoveryPolicyIneligible
		cleanTools, totalTools := 0, 0
		if attemptTools.len() > 0 {
			recoveryPolicy, cleanTools, totalTools = r.classifyCommittedRecovery(attemptTools, calls)
		}
		// P1-3 committed-result stream recovery: only when a retryable stream
		// fails AFTER a fully, cleanly settled read-only tool batch and before
		// Finish. Rebuild request from durable conversation (tail is committed
		// RoleTool results, NO synthetic user nudge — matching Codex history
		// retry and ZCode stream recovery), complete the tool-calling assistant
		// message first so tool.called pairs structurally, keep the same step
		// boundary open, and never re-execute old tool calls. Partial (aborted /
		// outcome_unknown) or mutation/non-read-only batches never wash into
		// safe recovery and fall through to normal failure with explicit note.
		if kind == retry && code != provider.CodeRepetitionLoop && ctx.Err() == nil &&
			attemptTools.len() > 0 && recoveryPolicy == recoveryPolicyRecoverable && canRetry {
			delay := r.retryDelayWithAdmissionCooldown(modelRef(model).ProviderID, attempts+1, err)
			attempts++
			traceFromContext(ctx).addCommittedRecovery()
			r.publishRetryScheduled(sessionID, workspaceID, attempts, r.opts.MaxRetries, delay, code)
			// Sleep backoff BEFORE completeMessage: on sleep interruption
			// closeOpenMessage closes the still-open streaming message exactly
			// once (preserving P0-1 once-per-message ledger).
			if !r.sleepRetryTraced(callCtx, delay, "primary", mcs) {
				r.closeOpenMessage(ctx, sessionID, messageID, text.String(), r.normalizeUsage(ctx, workspaceID, execution.model, rawUsage), &reasoning)
				return nil, errInterrupted
			}
			if err := r.completeMessage(ctx, sessionID, messageID, text.String(),
				r.normalizeUsage(ctx, workspaceID, execution.model, rawUsage), &reasoning); err != nil {
				return nil, &turnFailure{code: "internal_error", message: "cannot record the message"}
			}
			rebuilt, _, rebuildErr := r.providerRequest(ctx, sessionID)
			if rebuildErr != nil {
				return nil, &turnFailure{code: "internal_error", message: "cannot rebuild conversation after committed tool recovery"}
			}
			request = rebuilt
			messageID = protocol.NewID(protocol.PrefixMessage)
			if _, err := r.appendEvents(ctx, sessionID,
				eventInput(protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID, Step: step}),
			); err != nil {
				return nil, &turnFailure{code: "internal_error", message: "cannot record the message"}
			}
			r.setStreaming(sessionID, messageID, "")
			text.Reset()
			rawUsage = nil
			usage = nil
			calls = nil
			reasoning = reasoningTrace{}
			finishReason = ""
			nextCause = "continuation"
			continue
		}
		proposedRetry := (kind == retry || kind == failureInactivity) && canRetry && attemptTools.len() == 0 && len(calls) == 0
		if code == provider.CodeRepetitionLoop {
			// Degenerate stream resends have their own tight budget (2), separate
			// from transport retries (ZCode repetitionLoopMaxResends).
			proposedRetry = proposedRetry && repetitionResends < maxRepetitionResends
		}
		delay := r.retryDelayWithAdmissionCooldown(modelRef(model).ProviderID, attempts+1, err)
		decisionRetry := proposedRetry
		hookApplies := canRetry && attemptTools.len() == 0 && len(calls) == 0 && kind != failureInterrupted &&
			code != provider.CodeContextOverflow
		if hookApplies && r.opts.Hooks != nil {
			ref := modelRef(model)
			if r.opts.Hooks.Has(hook.DomainSession, hook.HookRetry, ref.ProviderID) {
				proposed := hook.SessionRetryDecision{Retry: proposedRetry}
				if proposedRetry {
					ms := float64(delay.Milliseconds())
					proposed.Delay = &ms
				}
				event := &hook.SessionRetry{
					SessionID: sessionID,
					Agent:     executionAgentID(execution),
					Model:     ref,
					Error:     hookSessionError(err, code, message),
					Attempt:   attempts + 2,
					Decision:  proposed,
				}
				r.opts.Hooks.TriggerSessionRetry(event)
				decisionRetry = event.Decision.Retry
				if decisionRetry && event.Decision.Delay != nil {
					value := *event.Decision.Delay
					if !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 && value <= maxHookDelayMs {
						delay = time.Duration(math.Ceil(value)) * time.Millisecond
					}
				}
			}
		}
		if decisionRetry {
			attempts++
			r.publishRetryScheduled(sessionID, workspaceID, attempts, r.opts.MaxRetries, delay, code)
			if !r.sleepRetryTraced(callCtx, delay, "primary", mcs) {
				r.closeOpenMessage(ctx, sessionID, messageID, text.String(), r.normalizeUsage(ctx, workspaceID, execution.model, rawUsage), &reasoning)
				return nil, errInterrupted
			}
			if code == provider.CodeRepetitionLoop {
				// Discard degenerate partial output from context and reissue the
				// same request from the prior anchor (ZCode streaming-recovery).
				repetitionResends++
				nextCause = "repetition_resend"
				emptyTrace := reasoningTrace{}
				r.closeOpenMessage(ctx, sessionID, messageID, "", nil, &emptyTrace)
				messageID = protocol.NewID(protocol.PrefixMessage)
				if _, err := r.appendEvents(ctx, sessionID,
					eventInput(protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID, Step: step}),
				); err != nil {
					return nil, &turnFailure{code: "internal_error", message: "cannot record the message"}
				}
				r.setStreaming(sessionID, messageID, "")
				text.Reset()
				rawUsage = nil
				usage = nil
				reasoning = reasoningTrace{}
				finishReason = ""
				continue
			}
			// Before any output the same message is retried. After partial
			// output — text or reasoning — the message is completed and a new
			// one continues it, so tokens and reasoning artifacts are never
			// merged across attempts.
			nextCause = "retry"
			if text.Len() > 0 || reasoning.length() > 0 {
				if err := r.completeMessage(ctx, sessionID, messageID, text.String(),
					r.normalizeUsage(ctx, workspaceID, execution.model, rawUsage), &reasoning); err != nil {
					return nil, &turnFailure{code: "internal_error", message: "cannot record the message"}
				}
				// Persist the continuation prompt durably BEFORE allocating the
				// next assistant message ID / MessageStarted, so both ULID order
				// and event sequence place it between partial and resumed
				// assistant messages across rebuilds and restarts (P1-5).
				if err := r.persistTurnNudge(ctx, sessionID, continuationPrompt, "Interrupted stream continuation"); err != nil {
					return nil, &turnFailure{code: "internal_error", message: "cannot persist stream continuation prompt"}
				}
				rebuilt, _, rebuildErr := r.providerRequest(ctx, sessionID)
				if rebuildErr != nil {
					return nil, &turnFailure{code: "internal_error", message: "cannot rebuild conversation after stream interruption"}
				}
				request = rebuilt
				messageID = protocol.NewID(protocol.PrefixMessage)
				if _, err := r.appendEvents(ctx, sessionID,
					eventInput(protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID, Step: step}),
				); err != nil {
					return nil, &turnFailure{code: "internal_error", message: "cannot record the message"}
				}
				r.setStreaming(sessionID, messageID, "")
				text.Reset()
				rawUsage = nil
				usage = nil
				reasoning = reasoningTrace{}
				finishReason = ""
				nextCause = "continuation"
			}
			continue
		}

		// Terminal: flush whatever was produced. The caller ends the step.
		r.closeOpenMessage(ctx, sessionID, messageID, text.String(), r.normalizeUsage(ctx, workspaceID, execution.model, rawUsage), &reasoning)
		switch kind {
		case failureInterrupted:
			return nil, errInterrupted
		case failureInactivity:
			return nil, errInactivity
		default:
			if attemptTools.len() > 0 {
				message += committedRecoveryNote(recoveryPolicy, cleanTools, totalTools, recoveryPolicy == recoveryPolicyRecoverable && canRetry)
			}
			return nil, &turnFailure{code: code, message: message}
		}
	}

	if err := r.completeMessage(ctx, sessionID, messageID, text.String(), usage, &reasoning); err != nil {
		return nil, &turnFailure{code: "internal_error", message: "cannot record the message"}
	}
	return &stepResult{calls: calls, text: text.String(), finishReason: finishReason, outcomes: stepOutcomes}, nil
}

const maxRetryAfterHonored = 15 * time.Minute

// retryDelay is the wait before attempt: the configured jittered backoff,
// raised to a provider's Retry-After (capped at 15 minutes, plus positive
// 0-20% jitter bounded at 5s so concurrent clients do not wake together).
func (r *Runtime) retryDelay(attempt int, err error) time.Duration {
	delay := r.opts.RetryDelay(attempt)
	var providerErr *provider.Error
	if errors.As(err, &providerErr) && providerErr.RetryAfter > 0 {
		after := min(providerErr.RetryAfter, maxRetryAfterHonored)
		spread := min(after/5, 5*time.Second)
		after += time.Duration(jitter() * float64(spread))
		if after > delay {
			delay = after
		}
	}
	return delay
}

// retryDelayWithAdmissionCooldown raises a retry's local delay to the shared
// provider Retry-After cooldown when the bucket is cooling (ZCode
// runner-retry.ts:92-111 retryDelayWithAdmissionCooldown: positive jitter of
// min(wait/5, 5s) is added only when cooldown exceeds local backoff, capped at
// 15 minutes). Limiter disabled (nil) keeps exact legacy retryDelay behavior.
func (r *Runtime) retryDelayWithAdmissionCooldown(providerID string, attempt int, err error) time.Duration {
	delay := r.retryDelay(attempt, err)
	if r.limiter == nil {
		return delay
	}
	rem := r.limiter.retryCooldownRemaining(providerID)
	if rem <= delay {
		return delay
	}
	spread := min(rem/5, 5*time.Second)
	jittered := rem + time.Duration(jitter()*float64(spread))
	return min(jittered, maxRetryAfterHonored)
}

// budgetLimitsForTurn selects configured BudgetLimits for a turn origin.
func (r *Runtime) budgetLimitsForTurn(isAutomation bool) BudgetLimits {
	switch {
	case isAutomation && r.opts.Budgets.Automation != nil:
		return *r.opts.Budgets.Automation
	case r.opts.Headless && r.opts.Budgets.Headless != nil:
		return *r.opts.Budgets.Headless
	case !isAutomation && !r.opts.Headless && r.opts.Budgets.InteractiveTree != nil:
		return *r.opts.Budgets.InteractiveTree
	default:
		return BudgetLimits{}
	}
}

// ensureExecutionTreePos loads session Depth/ParentID/root ancestor once per
// activeExecution on the execution actor goroutine (sessions never change
// parent after creation, so caching is exact and does zero repeat SQL).
func (r *Runtime) ensureExecutionTreePos(ctx context.Context, sessionID string, execution *activeExecution) {
	if execution.treePosLoaded {
		return
	}
	if r.store == nil || sessionID == "" {
		execution.sessionDepth.Store(0)
		execution.parentID = ""
		execution.rootSessionID = sessionID
		execution.treePosLoaded = true
		return
	}
	s, err := r.store.GetSession(ctx, sessionID)
	if err != nil || s == nil {
		// Fallback for this turn without caching a failed lookup: treat as
		// root session so interactive admission is not blocked by a read hiccup.
		execution.sessionDepth.Store(0)
		execution.parentID = ""
		execution.rootSessionID = sessionID
		return
	}
	execution.parentID = s.ParentID
	depth := s.Depth
	rootID := s.ID
	if s.ParentID != "" {
		cur := s.ParentID
		visited := map[string]bool{sessionID: true}
		for hops := 0; cur != "" && hops < 32 && !visited[cur]; hops++ {
			visited[cur] = true
			p, perr := r.store.GetSession(ctx, cur)
			if perr != nil || p == nil {
				rootID = cur
				break
			}
			rootID = p.ID
			cur = p.ParentID
		}
		if depth < 1 {
			depth = 1
		}
	}
	execution.sessionDepth.Store(depth)
	execution.rootSessionID = rootID
	execution.treePosLoaded = true
}

// publishRetryScheduled emits the live-only session.retry SSE status event.
func (r *Runtime) publishRetryScheduled(sessionID, workspaceID string, attempt, maxRetries int, delay time.Duration, code string) {
	if r.store == nil {
		return
	}
	data, err := json.Marshal(protocol.SessionRetryData{
		Attempt: attempt, MaxAttempts: maxRetries, DelayMs: delay.Milliseconds(), Code: code,
	})
	if err != nil {
		r.log.Warn("agent: encode retry status", "session", sessionID, "error", err)
		return
	}
	r.store.PublishTransient(state.NewTransientEvent(
		protocol.EventSessionRetry, sessionID, workspaceID, protocol.EventVersion1, data))
}

// appendReasoning merges one normalized reasoning event into the message's
// artifacts and reports whether it touched one. Text deltas of one artifact
// accumulate; a later metadata-only delta (a signature or encrypted payload)
// attaches to the artifact it closes. A new artifact starts after an indexed or
// signed one, so a multi-block response keeps its original order.
func appendReasoning(parts *[]provider.ReasoningPart, event *provider.ReasoningDelta) bool {
	if event.Meta != nil && event.Meta.ProviderID == "" && event.Meta.ModelID == "" &&
		event.Meta.Protocol == "" && event.Meta.Signature == "" && event.Meta.RedactedData == "" &&
		event.Meta.ItemID == "" && event.Meta.EncryptedContent == "" {
		event.Meta = nil
	}
	if event.Text != "" {
		if n := len(*parts); n > 0 {
			last := &(*parts)[n-1]
			if !hasReasoningArtifact(last.Meta) &&
				(last.Meta == nil || sameReasoningOrigin(last.Meta, event.Meta)) {
				last.Text += event.Text
				if last.Meta == nil {
					last.Meta = event.Meta
				}
				return true
			}
		}
		*parts = append(*parts, provider.ReasoningPart{Text: event.Text, Meta: event.Meta})
		return true
	}
	if event.Meta == nil {
		return false
	}
	if n := len(*parts); n > 0 {
		last := &(*parts)[n-1]
		if !hasReasoningArtifact(last.Meta) &&
			(last.Meta == nil || sameReasoningOrigin(last.Meta, event.Meta)) {
			if last.Meta == nil {
				last.Meta = event.Meta
			} else {
				mergeReasoningMeta(last.Meta, event.Meta)
			}
			return true
		}
	}
	*parts = append(*parts, provider.ReasoningPart{Meta: event.Meta})
	return true
}

// reasoningTrace is one message's reasoning artifacts and how long each took
// to arrive. The transcript labels a finished thought with its duration, as the
// reference's reasoning rows carry theirs.
type reasoningTrace struct {
	parts []provider.ReasoningPart
	spans []reasoningSpan
}

// reasoningSpan is one artifact's arrival window.
type reasoningSpan struct {
	start, end time.Time
}

// length reports how many artifacts the trace holds.
func (t *reasoningTrace) length() int { return len(t.parts) }

// append merges one reasoning delta, timing the artifact it belongs to: a new
// artifact opens a span, and a delta that extends the last one moves its end.
func (t *reasoningTrace) append(event *provider.ReasoningDelta, at time.Time) {
	before := len(t.parts)
	touched := appendReasoning(&t.parts, event)
	switch {
	case len(t.parts) > before:
		t.spans = append(t.spans, reasoningSpan{start: at, end: at})
	case touched && len(t.spans) > 0:
		t.spans[len(t.spans)-1].end = at
	}
}

// durationMs is one artifact's arrival window, never negative.
func (t *reasoningTrace) durationMs(index int) int64 {
	if index < 0 || index >= len(t.spans) {
		return 0
	}
	span := t.spans[index]
	if span.end.Before(span.start) {
		return 0
	}
	return span.end.Sub(span.start).Milliseconds()
}

func hasReasoningArtifact(meta *provider.ProviderMeta) bool {
	return meta != nil && (meta.Signature != "" || meta.RedactedData != "" ||
		meta.EncryptedContent != "" || meta.ItemID != "")
}

func sameReasoningOrigin(left, right *provider.ProviderMeta) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.ProviderID == right.ProviderID && left.ModelID == right.ModelID &&
		left.Protocol == right.Protocol
}

func mergeReasoningMeta(target, source *provider.ProviderMeta) {
	if source.ProviderID != "" {
		target.ProviderID = source.ProviderID
	}
	if source.ModelID != "" {
		target.ModelID = source.ModelID
	}
	if source.Protocol != "" {
		target.Protocol = source.Protocol
	}
	if source.Signature != "" {
		target.Signature = source.Signature
	}
	if source.RedactedData != "" {
		target.RedactedData = source.RedactedData
	}
	if source.ItemID != "" {
		target.ItemID = source.ItemID
	}
	if source.EncryptedContent != "" {
		target.EncryptedContent = source.EncryptedContent
	}
}

// data lowers accumulated reasoning to the durable event shape.
func (t *reasoningTrace) data() []protocol.MessageReasoningData {
	if t == nil || len(t.parts) == 0 {
		return nil
	}
	out := make([]protocol.MessageReasoningData, 0, len(t.parts))
	for i, part := range t.parts {
		item := protocol.MessageReasoningData{Text: part.Text, DurationMs: t.durationMs(i)}
		if part.Meta != nil {
			item.Meta = &protocol.ProviderMetaData{
				ProviderID:       part.Meta.ProviderID,
				ModelID:          part.Meta.ModelID,
				Protocol:         string(part.Meta.Protocol),
				Signature:        part.Meta.Signature,
				RedactedData:     part.Meta.RedactedData,
				ItemID:           part.Meta.ItemID,
				EncryptedContent: part.Meta.EncryptedContent,
			}
		}
		out = append(out, item)
	}
	return out
}

// closeOpenMessage flushes the streaming message before the step ends without a
// normal completion. A write failure is logged: the step is already ending.
func (r *Runtime) closeOpenMessage(ctx context.Context, sessionID, messageID, text string, usage *protocol.UsageData, reasoning *reasoningTrace) {
	if err := r.completeMessage(ctx, sessionID, messageID, text, usage, reasoning); err != nil {
		r.log.Error("agent: flush message", "session", sessionID, "message", messageID, "error", err)
	}
}

// readStream reads one provider stream to its finish event, handing tool calls
// to tools as each ToolCalls event arrives rather than at Finish. A read that
// produces nothing for the inactivity timeout returns errInactivity, which
// runStep retries (bounded by MaxRetries) before closing as inactivity.
func (r *Runtime) readStream(ctx context.Context, sessionID, workspaceID, messageID string, stream provider.Stream, text *strings.Builder, usage **provider.Usage, calls *[]provider.ToolCall, reasoning *reasoningTrace, finishReason *string, tools *stepTools) error {
	defer func() { _ = stream.Close() }()
	var dc *deltaBatcher
	if r.opts.DeltaBatchWindow > 0 {
		// Registered AFTER stream.Close defer so LIFO runs dc.close() first:
		// worker final flush is published and joined BEFORE stream.Close and
		// before readStream returns (so message.completed is never ahead of a
		// trailing delta). Off path (DeltaBatchWindow < 0) leaves dc nil and runs
		// the original inline publish lines with zero new goroutines/timers.
		dc = newDeltaBatcher(r, sessionID, workspaceID, messageID, r.opts.DeltaBatchWindow,
			r.opts.DeltaBatchMaxBytes, r.opts.DeltaBatchMaxEvents)
		defer dc.close()
	}
	var det *streamLoopDetector
	if r.opts.Harness.StreamLoopGuard {
		det = newStreamLoopDetector()
	}
	var at *attemptTelemetry
	if r.opts.Telemetry != nil {
		at = attemptTelemetryFromContext(ctx)
	}
	for {
		readCtx, cancel := context.WithTimeout(ctx, r.opts.InactivityTimeout)
		event, err := stream.Next(readCtx)
		timedOut := errors.Is(readCtx.Err(), context.DeadlineExceeded)
		cancel()

		if err != nil {
			switch {
			case ctx.Err() != nil:
				return ctx.Err()
			case timedOut:
				return errInactivity
			case errors.Is(err, io.EOF):
				return &provider.Error{
					Code:      provider.CodeIncompleteStream,
					Message:   "provider stream ended without finishing",
					Retryable: true,
				}
			default:
				return err
			}
		}
		if at != nil {
			at.observe(event, time.Now())
		}

		switch event := event.(type) {
		case *provider.TextDelta:
			if event.Text == "" {
				continue
			}
			if det.observeDelta("text", event.Text) {
				return &provider.Error{Code: provider.CodeRepetitionLoop, Message: "Model output degenerated into a repetition loop in text; discarding partial stream.", Retryable: true}
			}
			text.WriteString(event.Text)
			if dc != nil {
				dc.add(false, event.Text)
			} else {
				r.appendStreamingText(sessionID, messageID, event.Text)
				r.publishDelta(sessionID, workspaceID, messageID, event.Text)
			}
		case *provider.ReasoningDelta:
			if det.observeDelta("reasoning", event.Text) {
				return &provider.Error{Code: provider.CodeRepetitionLoop, Message: "Model output degenerated into a repetition loop in reasoning; discarding partial stream.", Retryable: true}
			}
			reasoning.append(event, time.Now())
			if event.Text != "" {
				if dc != nil {
					dc.add(true, event.Text)
				} else {
					r.appendStreamingReasoning(sessionID, messageID, event.Text)
					r.publishReasoningDelta(sessionID, workspaceID, messageID, event.Text)
				}
			}
		case *provider.Usage:
			copied := *event
			*usage = &copied
		case *provider.ToolCalls:
			if len(event.Calls) == 0 || tools.disableAll {
				// tools.disableAll (maxSteps final step): never execute tools.
				continue
			}
			if dc != nil {
				// Flush pending text before durable tool.called / tool execution so
				// non-coalescible tool boundaries never overtake buffered text.
				dc.flushSync()
			}
			if det != nil {
				looped := false
				for _, call := range event.Calls {
					if det.observeToolCall(call.Name, canonicalToolInput(call.Input)) {
						looped = true
						break
					}
				}
				if looped {
					return &provider.Error{Code: provider.CodeRepetitionLoop, Message: "Model emitted repeated identical tool calls in one response; discarding batch.", Retryable: true}
				}
			}
			if err := tools.start(messageID, event.Calls); err != nil {
				return err
			}
			*calls = append(*calls, event.Calls...)
		case *provider.Finish:
			*finishReason = strings.ToLower(strings.TrimSpace(event.Reason))
			return nil
		}
	}
}

// failureKind classifies a provider failure.
type failureKind int

const (
	failureTerminal failureKind = iota
	failureInterrupted
	failureInactivity
	retry
)

func (r *Runtime) classify(ctx context.Context, err error) (failureKind, string, string) {
	switch {
	case ctx.Err() != nil:
		return failureInterrupted, "", ""
	case errors.Is(err, errInactivity):
		return failureInactivity, "", ""
	}
	var providerErr *provider.Error
	if errors.As(err, &providerErr) {
		detail := sanitizeFailure(providerErr.Message)
		// A context overflow is terminal whatever an adapter's retry flag says:
		// the same request cannot fit, and the runtime decides whether to
		// compact and retry it once.
		if providerErr.Code == provider.CodeContextOverflow {
			return failureTerminal, providerErr.Code, detail
		}
		if providerErr.Retryable {
			return retry, providerErr.Code, detail
		}
		return failureTerminal, providerErr.Code, detail
	}
	return failureTerminal, provider.CodeServerError, "provider stream failed"
}

// completeMessage records the final text of the message being streamed.
func (r *Runtime) completeMessage(ctx context.Context, sessionID, messageID, text string, usage *protocol.UsageData, reasoning *reasoningTrace) error {
	persist, cancel := persistContext(ctx)
	defer cancel()
	_, err := r.appendStoreTraced(persist, sessionID, appendBatch, eventInput(protocol.EventMessageCompleted,
		&protocol.MessageCompletedData{
			MessageID: messageID,
			Text:      text,
			Usage:     usage,
			Reasoning: reasoning.data(),
		}))
	if err != nil {
		return fmt.Errorf("agent: complete message: %w", err)
	}
	r.clearStreamingMessage(sessionID, messageID)
	return nil
}

// endStep closes the step and records its snapshot. The write is detached from
// the execution's cancellation, so an interrupt still leaves the step's end
// boundary durable. Snapshot failures are diagnostics, never step failures.
func (r *Runtime) endStep(ctx context.Context, sessionID string, execution *activeExecution) {
	if !execution.stepOpen {
		return
	}
	execution.stepOpen = false
	persist, cancel := persistContext(ctx)
	defer cancel()

	start := execution.stepStart
	execution.stepStart = nil
	data := &protocol.StepEndedData{Step: execution.step}
	end := r.captureStep(persist, sessionID)
	if end != nil {
		data.SnapshotID = end.ID
		data.SnapshotTreeID = end.TreeID
		data.SnapshotFiles = r.changedFiles(persist, sessionID, start, end)
	}
	if _, err := r.appendStoreTraced(persist, sessionID, appendBatch, eventInput(protocol.EventStepEnded, data)); err != nil {
		r.log.Error("agent: end step", "session", sessionID, "step", execution.step, "error", err)
	}
}

// todoReminder builds the transient todo text appended to a model request. It
// is never stored: the durable conversation does not contain it, and a later
// request rebuilds it from the projection.
func (r *Runtime) todoReminder(ctx context.Context, sessionID string) string {
	items, err := r.store.ListTodos(ctx, sessionID)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Warn("agent: read todos for reminder", "session", sessionID, "error", err)
		}
		return ""
	}
	return todo.Reminder(items)
}

func (r *Runtime) publishDelta(sessionID, workspaceID, messageID, delta string) {
	raw, err := json.Marshal(protocol.MessageDeltaData{MessageID: messageID, Text: delta})
	if err != nil {
		return
	}
	r.store.PublishTransient(state.NewTransientEvent(protocol.EventMessageDelta,
		sessionID, workspaceID, protocol.EventVersion1, raw))
}

func (r *Runtime) publishReasoningDelta(sessionID, workspaceID, messageID, delta string) {
	raw, err := json.Marshal(protocol.MessageReasoningDeltaData{MessageID: messageID, Text: delta})
	if err != nil {
		return
	}
	r.store.PublishTransient(state.NewTransientEvent(protocol.EventMessageReasoning,
		sessionID, workspaceID, protocol.EventVersion1, raw))
}

func sleep(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
