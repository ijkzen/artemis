package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"runtime/debug"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/todo"
	"github.com/ijkzen/artemis/protocol"
)

var (
	// errInactivity reports a provider stream that sent nothing for the
	// inactivity timeout. The execution closes as interrupted/inactivity.
	errInactivity = errors.New("agent: provider stream is inactive")
	// errInterrupted reports that the running execution was stopped.
	errInterrupted = errors.New("agent: execution was interrupted")
)

// continuationPrompt asks the model to resume a response that was cut off by
// a retry after partial output.
const continuationPrompt = "The previous response was interrupted. Continue it from where it stopped."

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
	terminal := false
	executionID := ""
	defer func() {
		if recovered := recover(); recovered != nil {
			r.log.Error("agent: execution panic", "session", sessionID, "panic", recovered,
				"stack", string(debug.Stack()))
			if !terminal && executionID != "" {
				persist, cancel := persistContext(context.Background())
				if messageID, text, ok := r.Streaming(sessionID); ok {
					_ = r.completeMessage(persist, sessionID, messageID, text, nil)
				}
				// A panic can leave a call without its terminal fact. Close
				// those calls before the execution, so nothing stays open.
				if open, err := r.store.OpenToolCalls(persist, sessionID); err == nil {
					for _, call := range open {
						_, _ = r.store.AppendBatch(persist, sessionID, eventInput(protocol.EventToolFailed,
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
					_, _ = r.store.AppendBatch(persist, sessionID,
						eventInput(protocol.EventInboxReset, &protocol.InboxResetData{ItemID: execution.itemID}),
						eventInput(protocol.EventExecutionFailed, &protocol.ExecutionFailedData{
							Code: "panic", Message: "internal error",
						}))
				} else {
					_, _ = r.store.AppendBatch(persist, sessionID,
						eventInput(protocol.EventExecutionFailed, &protocol.ExecutionFailedData{
							Code: "panic", Message: "internal error",
						}))
				}
				cancel()
			}
		}
		r.clearStreaming(sessionID)
	}()

	started, err := r.appendEvents(ctx, sessionID, eventInput(protocol.EventExecutionStarted,
		&protocol.ExecutionStartedData{Model: r.opts.Model}))
	if err != nil {
		r.log.Error("agent: open execution", "session", sessionID, "error", err)
		return false
	}
	executionID = started[0].ID

	first := true
	for {
		if ctx.Err() != nil {
			r.closeInterrupted(ctx, sessionID, execution.interruptReason(), "")
			terminal = true
			return true
		}
		var item *state.InboxItem
		if first {
			item, err = r.store.NextPendingItem(ctx, sessionID)
		} else {
			item, err = r.store.NextPendingSteer(ctx, sessionID)
		}
		if errors.Is(err, state.ErrNotFound) {
			break
		}
		if err != nil {
			if ctx.Err() != nil {
				r.closeInterrupted(ctx, sessionID, execution.interruptReason(), "")
				terminal = true
				return true
			}
			r.log.Error("agent: read inbox", "session", sessionID, "error", err)
			r.finishFailed(ctx, sessionID, executionID, "internal_error", "cannot read the session inbox")
			return false
		}
		first = false

		if _, err := r.appendEvents(ctx, sessionID, eventInput(protocol.EventInboxDelivered,
			&protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: executionID})); err != nil {
			r.log.Error("agent: mark inbox delivery", "session", sessionID, "item", item.ID, "error", err)
			r.finishFailed(ctx, sessionID, executionID, "internal_error", "cannot record the inbox delivery")
			return false
		}

		execution.itemID = item.ID
		turnErr := r.runTurn(ctx, sessionID, workspaceID, execution)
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
			if _, err := r.appendEvents(ctx, sessionID,
				eventInput(protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: item.ID}),
				eventInput(protocol.EventExecutionFailed, &protocol.ExecutionFailedData{
					Code: failure.code, Message: failure.message,
				})); err != nil {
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

	if _, err := r.appendEvents(ctx, sessionID,
		eventInput(protocol.EventExecutionSucceeded, &protocol.ExecutionSucceededData{})); err != nil {
		r.log.Error("agent: close execution", "session", sessionID, "error", err)
	}
	terminal = true
	return false
}

// closeInterrupted flushes the terminal fact of a stopped execution and, when
// a turn was in progress, returns its item to the inbox.
func (r *Runtime) closeInterrupted(ctx context.Context, sessionID string, reason protocol.InterruptReason, itemID string) {
	inputs := make([]state.EventInput, 0, 2)
	if itemID != "" {
		inputs = append(inputs, eventInput(protocol.EventInboxReset, &protocol.InboxResetData{ItemID: itemID}))
	}
	inputs = append(inputs, eventInput(protocol.EventExecutionInterrupted,
		&protocol.ExecutionInterruptedData{Reason: reason}))
	if _, err := r.appendEvents(ctx, sessionID, inputs...); err != nil {
		r.log.Error("agent: close interrupted execution", "session", sessionID, "error", err)
	}
}

// finishFailed closes an execution that could not continue. It is used when
// no turn is in progress.
func (r *Runtime) finishFailed(ctx context.Context, sessionID, executionID, code, message string) {
	persist, cancel := persistContext(ctx)
	defer cancel()
	if _, err := r.store.AppendBatch(persist, sessionID,
		eventInput(protocol.EventExecutionFailed, &protocol.ExecutionFailedData{Code: code, Message: message})); err != nil {
		r.log.Error("agent: close failed execution", "session", sessionID, "execution", executionID, "error", err)
	}
}

// appendEvents records durable events with a context that survives the
// execution's cancellation, so an interrupt or shutdown can still flush.
func (r *Runtime) appendEvents(ctx context.Context, sessionID string, inputs ...state.EventInput) ([]state.Event, error) {
	persist, cancel := persistContext(ctx)
	defer cancel()
	return r.store.AppendBatch(persist, sessionID, inputs...)
}

// runTurn handles the model loop for one admitted item. It runs steps until
// the model emits no tool calls.
func (r *Runtime) runTurn(ctx context.Context, sessionID, workspaceID string, execution *activeExecution) error {
	messages, err := r.store.ListMessages(ctx, sessionID)
	if err != nil {
		if ctx.Err() != nil {
			return errInterrupted
		}
		return &turnFailure{code: "internal_error", message: "cannot read the conversation"}
	}
	exchanges, err := r.store.ToolExchanges(ctx, sessionID)
	if err != nil {
		if ctx.Err() != nil {
			return errInterrupted
		}
		return &turnFailure{code: "internal_error", message: "cannot read the tool history"}
	}
	request := r.buildProviderMessages(ctx, messages, exchanges)
	for {
		step, err := r.runStep(ctx, sessionID, workspaceID, execution, request)
		if err != nil {
			r.endStep(ctx, sessionID, execution.step)
			return err
		}
		if len(step.calls) == 0 {
			r.endStep(ctx, sessionID, execution.step)
			return nil
		}
		// A step with tool calls runs another step once every call is
		// terminal. A failed call is fed back as its tool result; it never
		// fails its siblings or the turn.
		results, err := r.runTools(ctx, sessionID, workspaceID, step.messageID, step.calls)
		r.endStep(ctx, sessionID, execution.step)
		if err != nil {
			return err
		}
		// The assistant message and the tool results must name each call the
		// same way; a provider that omitted a call ID is served the
		// server-assigned one.
		calls := make([]provider.ToolCall, len(step.calls))
		for i, call := range step.calls {
			call.ID = results[i].CallID
			calls[i] = call
		}
		request = append(request, provider.Message{
			Role: provider.RoleAssistant, Text: step.text, ToolCalls: calls,
		})
		for _, result := range results {
			request = append(request, provider.Message{
				Role: provider.RoleTool, ToolCallID: result.CallID, Text: result.Text, Parts: result.Parts,
			})
		}
	}
}

// stepResult is one completed step: the assistant message it produced and the
// tool calls the model emitted.
type stepResult struct {
	messageID string
	text      string
	calls     []provider.ToolCall
}

// runStep performs one model request and records its durable message
// boundaries. It returns the assistant message and the tool calls the model
// emitted; the caller ends the step once those calls are terminal.
func (r *Runtime) runStep(ctx context.Context, sessionID, workspaceID string, execution *activeExecution, messages []provider.Message) (*stepResult, error) {
	execution.step++
	step := execution.step
	messageID := protocol.NewID(protocol.PrefixMessage)
	if _, err := r.appendEvents(ctx, sessionID,
		eventInput(protocol.EventStepStarted, &protocol.StepStartedData{Step: step, MessageID: messageID}),
		eventInput(protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID, Step: step}),
	); err != nil {
		r.log.Error("agent: open step", "session", sessionID, "step", step, "error", err)
		return nil, &turnFailure{code: "internal_error", message: "cannot record the step"}
	}
	r.setStreaming(sessionID, messageID, "")
	defer r.clearStreaming(sessionID)

	var text strings.Builder
	var usage *protocol.UsageData
	var calls []provider.ToolCall
	request := append([]provider.Message(nil), messages...)
	reminder := r.todoReminder(ctx, sessionID)
	attempts := 0
	for {
		attempt := request
		if reminder != "" {
			// The reminder is transient: it rides this request only and is
			// rebuilt from the durable projection for the next one. It is
			// appended at the tail, never into a system prefix.
			attempt = append(append([]provider.Message(nil), request...),
				provider.Message{Role: provider.RoleUser, Text: reminder})
		}
		stream, err := r.opts.Provider.Stream(ctx, provider.Request{
			Model: r.opts.Model, Messages: attempt, Tools: r.toolDefinitions(),
		})
		if err == nil {
			err = r.readStream(ctx, sessionID, workspaceID, messageID, stream, &text, &usage, &calls)
		}
		if err == nil {
			break
		}

		kind, code, message := r.classify(ctx, err)
		if kind == retry && attempts < r.opts.MaxRetries {
			attempts++
			delay := r.opts.RetryDelay(attempts)
			var providerErr *provider.Error
			if errors.As(err, &providerErr) && providerErr.RetryAfter > delay {
				delay = providerErr.RetryAfter
			}
			if !sleep(ctx, delay) {
				_ = r.completeMessage(ctx, sessionID, messageID, text.String(), usage)
				return nil, errInterrupted
			}
			// Before any output the same message is retried. After partial
			// output the message is completed and a new one continues it, so
			// tokens are never delivered twice under one message.
			if text.Len() > 0 {
				partial := text.String()
				if err := r.completeMessage(ctx, sessionID, messageID, partial, usage); err != nil {
					return nil, &turnFailure{code: "internal_error", message: "cannot record the message"}
				}
				messageID = protocol.NewID(protocol.PrefixMessage)
				if _, err := r.appendEvents(ctx, sessionID,
					eventInput(protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID, Step: step}),
				); err != nil {
					return nil, &turnFailure{code: "internal_error", message: "cannot record the message"}
				}
				r.setStreaming(sessionID, messageID, "")
				request = append(request,
					provider.Message{Role: provider.RoleAssistant, Text: partial},
					provider.Message{Role: provider.RoleUser, Text: continuationPrompt},
				)
				text.Reset()
				usage = nil
			}
			continue
		}

		// Terminal: flush whatever was produced. The caller ends the step.
		if err := r.completeMessage(ctx, sessionID, messageID, text.String(), usage); err != nil {
			r.log.Error("agent: flush message", "session", sessionID, "message", messageID, "error", err)
		}
		switch kind {
		case failureInterrupted:
			return nil, errInterrupted
		case failureInactivity:
			return nil, errInactivity
		default:
			return nil, &turnFailure{code: code, message: message}
		}
	}

	if err := r.completeMessage(ctx, sessionID, messageID, text.String(), usage); err != nil {
		return nil, &turnFailure{code: "internal_error", message: "cannot record the message"}
	}
	return &stepResult{messageID: messageID, text: text.String(), calls: calls}, nil
}

// readStream reads one provider stream to its finish event. A read that
// produces nothing for the inactivity timeout ends the execution, not the
// step: a stalled provider is never silently retried.
func (r *Runtime) readStream(ctx context.Context, sessionID, workspaceID, messageID string, stream provider.Stream, text *strings.Builder, usage **protocol.UsageData, calls *[]provider.ToolCall) error {
	defer func() { _ = stream.Close() }()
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

		switch event := event.(type) {
		case *provider.TextDelta:
			if event.Text == "" {
				continue
			}
			text.WriteString(event.Text)
			r.appendStreamingText(sessionID, messageID, event.Text)
			r.publishDelta(sessionID, workspaceID, messageID, event.Text)
		case *provider.Usage:
			*usage = &protocol.UsageData{
				InputTokens:      event.InputTokens,
				OutputTokens:     event.OutputTokens,
				ReasoningTokens:  event.ReasoningTokens,
				CacheReadTokens:  event.CacheReadTokens,
				CacheWriteTokens: event.CacheWriteTokens,
			}
		case *provider.ToolCalls:
			*calls = append(*calls, event.Calls...)
		case *provider.Finish:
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
		if providerErr.Retryable {
			return retry, providerErr.Code, detail
		}
		return failureTerminal, providerErr.Code, detail
	}
	return failureTerminal, provider.CodeServerError, "provider stream failed"
}

// completeMessage records the final text of the message being streamed.
func (r *Runtime) completeMessage(ctx context.Context, sessionID, messageID, text string, usage *protocol.UsageData) error {
	persist, cancel := persistContext(ctx)
	defer cancel()
	_, err := r.store.AppendBatch(persist, sessionID, eventInput(protocol.EventMessageCompleted,
		&protocol.MessageCompletedData{MessageID: messageID, Text: text, Usage: usage}))
	if err != nil {
		return fmt.Errorf("agent: complete message: %w", err)
	}
	return nil
}

func (r *Runtime) endStep(ctx context.Context, sessionID string, step int64) {
	persist, cancel := persistContext(ctx)
	defer cancel()
	if _, err := r.store.AppendBatch(persist, sessionID, eventInput(protocol.EventStepEnded,
		&protocol.StepEndedData{Step: step})); err != nil {
		r.log.Error("agent: end step", "session", sessionID, "step", step, "error", err)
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
