package sdk

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// RunOutcome is how an execution ended.
type RunOutcome string

// The terminal outcomes of an execution.
const (
	RunSucceeded   RunOutcome = "succeeded"
	RunFailed      RunOutcome = "failed"
	RunInterrupted RunOutcome = "interrupted"
)

// RunOptions tunes Run. The zero value is ready to use.
type RunOptions struct {
	// ID is an optional client-supplied msg_ ID, passed to Prompt.
	ID protocol.ID
	// Delivery steers a running execution or queues for the next one. Empty
	// means queue, the server's default.
	Delivery protocol.InboxDelivery
	// ReconnectBase and ReconnectMax bound the backoff between log attaches.
	// Zero uses 500 milliseconds and 30 seconds.
	ReconnectBase time.Duration
	ReconnectMax  time.Duration
	// HeartbeatTimeout fails a stream that sends nothing for this long. Zero
	// uses 45 seconds.
	HeartbeatTimeout time.Duration
}

// RunResult is the terminal execution outcome Run observed.
type RunResult struct {
	// Outcome is the terminal event's outcome.
	Outcome RunOutcome
	// Reason is the interrupt reason when Outcome is RunInterrupted.
	Reason protocol.InterruptReason
	// Code and Detail describe a failed execution. Detail is redacted.
	Code   string
	Detail string
	// Message is the assistant message produced by the execution, including
	// partial text flushed by an interruption or failure.
	Message *protocol.Message
}

// Run submits one prompt, follows the session's durable log to the terminal
// execution event, and returns its outcome. Following the log, not a fresh
// sync read, means events committed while the caller was disconnected are
// replayed rather than skipped, so the result never depends on timing.
//
// A failed execution is a RunResult with Outcome RunFailed, not an error.
// Errors are transport, protocol, and admission failures: an *APIError, an
// ErrPromptConsumed for a replayed prompt ID, ErrSessionDeleted, the context
// error, or a stream failure that cannot be recovered.
//
// Run reattaches the log from the last sequence it saw rather than using
// WatchSession. The watcher's reconnect performs a sync read, which folds
// events committed while disconnected into the read; Run must observe those
// events (the delivery, the completed message, the terminal) rather than have
// them summarized away.
func (c *Client) Run(ctx context.Context, sessionID protocol.ID, text string, opts RunOptions) (*RunResult, error) {
	current, err := c.SessionSync(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	after := current.Watermark

	prompt, err := c.Prompt(ctx, sessionID, PromptRequest{ID: opts.ID, Text: text, Delivery: opts.Delivery})
	if err != nil {
		return nil, err
	}
	if prompt.Inbox.State == protocol.InboxStateConsumed {
		return nil, fmt.Errorf("%w: %s", ErrPromptConsumed, prompt.Inbox.ID)
	}
	itemID := string(prompt.Inbox.ID)

	base, max := opts.ReconnectBase, opts.ReconnectMax
	if base <= 0 {
		base = clientkit.DefaultBackoffBase
	}
	if max <= 0 {
		max = clientkit.DefaultBackoffMax
	}
	backoff := clientkit.NewBackoff(base, max)
	var retryAfter time.Duration
	var ours *protocol.Message
	delivered := false

	for {
		stream, err := c.openStream(ctx, sessionLogPath(sessionID, after, true), opts.HeartbeatTimeout)
		if err == nil {
			attached := time.Now()
			var result *RunResult
			result, after, err = followRun(ctx, stream, itemID, after, ours, delivered)
			_ = stream.Close()
			if result != nil {
				return result, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var api *APIError
			switch {
			case errors.Is(err, ErrSessionDeleted), errors.Is(err, ErrMalformedEvent):
				return nil, err
			case errors.Is(err, ErrStreamStalled):
				// A silent stream is a dead connection: reconnect.
			case errors.As(err, &api) && !api.Retryable():
				return nil, err
			case errors.As(err, &api):
				retryAfter = api.RetryAfter
			case err != nil:
				return nil, err
			default:
				return nil, errors.New("sdk: run ended without a terminal execution event")
			}
			if time.Since(attached) >= backoff.Base() {
				backoff.Reset()
			}
		} else {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var api *APIError
			switch {
			case errors.As(err, &api) && !api.Retryable():
				return nil, err
			case errors.As(err, &api):
				retryAfter = api.RetryAfter
			default:
				return nil, err
			}
		}

		delay := backoff.Next()
		if retryAfter > delay {
			delay = retryAfter
		}
		retryAfter = 0
		if !clientkit.SleepFor(ctx, delay) {
			return nil, ctx.Err()
		}
	}
}

// followRun reads one attached log until the execution that delivered the
// prompt reaches its terminal event. A non-nil result ends the run cleanly; a
// nil result with an error is a stream failure.
func followRun(ctx context.Context, stream *clientkit.EventStream, itemID string, after int64, ours *protocol.Message, delivered bool) (*RunResult, int64, error) {
	for {
		envelope, err := stream.Next()
		if err != nil {
			if ctx.Err() != nil {
				return nil, after, ctx.Err()
			}
			return nil, after, publicError(err)
		}
		if meta, ok := envelope.Durable.Get(); ok {
			after = meta.Seq
		}

		switch envelope.Type {
		case protocol.EventInboxDelivered:
			data, err := decodeEvent[*protocol.InboxDeliveredData](envelope)
			if err != nil {
				return nil, after, err
			}
			if data.ItemID == itemID {
				delivered = true
				ours = nil
			}
		case protocol.EventMessageCompleted:
			if !delivered {
				continue
			}
			data, err := decodeEvent[*protocol.MessageCompletedData](envelope)
			if err != nil {
				return nil, after, err
			}
			ours = &protocol.Message{
				ID:      protocol.ID(data.MessageID),
				Role:    protocol.MessageRoleAssistant,
				Text:    data.Text,
				Status:  protocol.MessageStatusComplete,
				Created: envelope.Created,
			}
		case protocol.EventExecutionSucceeded:
			if !delivered {
				continue
			}
			return &RunResult{Outcome: RunSucceeded, Message: ours}, after, nil
		case protocol.EventExecutionFailed:
			if !delivered {
				continue
			}
			data, err := decodeEvent[*protocol.ExecutionFailedData](envelope)
			if err != nil {
				return nil, after, err
			}
			return &RunResult{Outcome: RunFailed, Code: data.Code, Detail: data.Message, Message: ours}, after, nil
		case protocol.EventExecutionInterrupted:
			if !delivered {
				continue
			}
			data, err := decodeEvent[*protocol.ExecutionInterruptedData](envelope)
			if err != nil {
				return nil, after, err
			}
			return &RunResult{Outcome: RunInterrupted, Reason: data.Reason, Message: ours}, after, nil
		case protocol.EventSessionDeleted:
			return nil, after, ErrSessionDeleted
		}
		if err := ctx.Err(); err != nil {
			return nil, after, err
		}
	}
}

// decodeEvent decodes one known event payload. A decode failure is a protocol
// violation the caller must not paper over.
func decodeEvent[T protocol.EventData](envelope protocol.EventEnvelope) (T, error) {
	var zero T
	decoded, err := protocol.DecodeEventData(envelope.Type, eventVersion(envelope), envelope.Data)
	if err != nil {
		return zero, fmt.Errorf("%w: %s payload: %v", ErrMalformedEvent, envelope.Type, err)
	}
	typed, ok := decoded.(T)
	if !ok {
		return zero, fmt.Errorf("%w: %s payload type %T", ErrMalformedEvent, envelope.Type, decoded)
	}
	return typed, nil
}

func eventVersion(envelope protocol.EventEnvelope) int64 {
	if meta, ok := envelope.Durable.Get(); ok {
		return meta.Version
	}
	return protocol.EventVersion1
}
