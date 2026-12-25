package clientkit

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"time"

	"github.com/ijkzen/artemis/protocol"
)

// UnknownEventVersionError reports a known event type at a version this build
// does not understand. The session cannot be projected safely from here; the
// caller must treat it as stale rather than guess at the payload.
type UnknownEventVersionError struct {
	EventType string
	Version   int64
}

func (e *UnknownEventVersionError) Error() string {
	return fmt.Sprintf("clientkit: session is stale: %s version %d is not understood", e.EventType, e.Version)
}

// Watcher is the gap-free way to follow a session: it performs a sync read,
// attaches the durable log at the read's watermark, and after any drop
// performs a fresh sync read and attaches again. Events committed while
// disconnected are reflected in the new sync read instead of being replayed,
// so a caller that applies every sync read and every event sees no gap.
type Watcher struct {
	// Sync performs the session's sync read.
	Sync func(ctx context.Context) (*protocol.SessionSync, error)
	// OpenStream attaches to the session's durable log after a sequence.
	OpenStream func(ctx context.Context, after int64) (*EventStream, error)
	// OnSync, when set, receives every sync read before the log attaches.
	OnSync func(ctx context.Context, sync *protocol.SessionSync) error
	// Backoff spaces out reconnect attempts. Nil uses the default schedule.
	Backoff *Backoff
}

// Watch streams the session's events until ctx is done. It yields every
// event the server sends, including one log.synced per attach, and ends with
// the error that stopped it: a non-retryable APIError, a malformed event, an
// UnknownEventVersionError, or the context error. The session's
// session.deleted event ends the watch cleanly.
//
// Every reconnect waits for the backoff, whatever ended the last attempt: a
// failed sync read, a dropped or stalled stream, or a gap. A stream that
// stayed attached for a while was healthy, so the next reconnect starts over
// from the first delay.
//
// Two things are never papered over. A known event type at an unknown version
// leaves the session stale, so the watch ends. A gap in the live stream is
// recovered by a fresh sync read and attach.
func (w *Watcher) Watch(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
	return func(yield func(protocol.EventEnvelope, error) bool) {
		backoff := w.Backoff
		if backoff == nil {
			backoff = NewBackoff(DefaultBackoffBase, DefaultBackoffMax)
		}
		// A server's Retry-After is honored when it asks for longer than the
		// schedule does.
		var retryAfter time.Duration
		for attempt := 0; ; attempt++ {
			if attempt > 0 {
				delay := backoff.NextAfter(retryAfter)
				// A cut by the owner ends the wait while ctx lives, and the
				// reconnect happens at once instead of on the schedule.
				if !backoff.Wait(ctx, delay) && ctx.Err() != nil {
					yield(protocol.EventEnvelope{}, ctx.Err())
					return
				}
			}
			retryAfter = 0

			sync, err := w.Sync(ctx)
			if err != nil {
				if w.over(ctx, err, yield, &retryAfter) {
					return
				}
				continue
			}
			if w.OnSync != nil {
				if err := w.OnSync(ctx, sync); err != nil {
					yield(protocol.EventEnvelope{}, err)
					return
				}
			}

			stream, err := w.OpenStream(ctx, sync.Watermark)
			if err != nil {
				if w.over(ctx, err, yield, &retryAfter) {
					return
				}
				continue
			}
			attached := time.Now()

			// The attach point is the last sequence accounted for, so the
			// first event the stream delivers must be the next one.
			lastSeq := sync.Watermark
		stream:
			for {
				envelope, err := stream.Next()
				if err != nil {
					break stream
				}

				if meta, ok := envelope.Durable.Get(); ok && protocol.UnknownEventVersion(envelope.Type, meta.Version) {
					_ = stream.Close()
					yield(protocol.EventEnvelope{}, &UnknownEventVersionError{
						EventType: envelope.Type,
						Version:   meta.Version,
					})
					return
				}

				switch {
				case envelope.Type == protocol.EventLogSynced:
					watermark, err := logWatermark(envelope)
					if err != nil {
						_ = stream.Close()
						yield(protocol.EventEnvelope{}, err)
						return
					}
					lastSeq = watermark
				case envelope.Durable.IsSet():
					seq := envelope.Durable.Value.Seq
					if seq != lastSeq+1 {
						break stream // resync from a sync read instead of guessing
					}
					lastSeq = seq
				}

				if !yield(envelope, nil) {
					_ = stream.Close()
					return
				}
				if envelope.Type == protocol.EventSessionDeleted {
					_ = stream.Close()
					return // the session's last event; nothing can follow
				}
			}
			_ = stream.Close()

			if ctx.Err() != nil {
				yield(protocol.EventEnvelope{}, ctx.Err())
				return
			}
			// A malformed event is a protocol violation, not a dropped stream.
			if errors.Is(err, ErrMalformedEvent) {
				yield(protocol.EventEnvelope{}, err)
				return
			}
			if time.Since(attached) >= backoff.Base() {
				backoff.Reset()
			}
		}
	}
}

// over reports whether an error from the sync read or the attach ends the
// watch. When it does not, it records a server's Retry-After for the next
// reconnect.
func (w *Watcher) over(ctx context.Context, err error, yield func(protocol.EventEnvelope, error) bool, retryAfter *time.Duration) bool {
	if ctx.Err() != nil {
		yield(protocol.EventEnvelope{}, ctx.Err())
		return true
	}
	var api *APIError
	var relayErr *RelayError
	switch {
	case errors.Is(err, ErrMalformedEvent):
		yield(protocol.EventEnvelope{}, err)
		return true
	case errors.As(err, &api) && !api.Retryable():
		yield(protocol.EventEnvelope{}, err)
		return true
	case errors.As(err, &relayErr) && relayErrorStopsRetries(relayErr):
		// Relay credential refusal (401/403) or protocol mismatch (426): no
		// retry of the same stream can succeed; hand it to the connection
		// owner, which classifies and parks it.
		yield(protocol.EventEnvelope{}, err)
		return true
	}
	if api != nil && api.RetryAfter > *retryAfter {
		*retryAfter = api.RetryAfter
	}
	if relayErr != nil && relayErr.RetryAfter > *retryAfter {
		*retryAfter = relayErr.RetryAfter
	}
	return false
}

// relayErrorStopsRetries mirrors classifyFailure's terminal relay statuses
// for the Watcher's inner retry loop.
func relayErrorStopsRetries(err *RelayError) bool {
	if err == nil {
		return false
	}
	return err.Status == http.StatusUnauthorized ||
		err.Status == http.StatusForbidden ||
		err.Status == http.StatusUpgradeRequired
}

// logWatermark reads the sequence a log.synced event reports.
func logWatermark(envelope protocol.EventEnvelope) (int64, error) {
	data, err := protocol.DecodeEventData(protocol.EventLogSynced, protocol.EventVersion1, envelope.Data)
	if err != nil {
		return 0, fmt.Errorf("%w: log.synced payload: %v", ErrMalformedEvent, err)
	}
	return data.(*protocol.LogSyncedData).Watermark, nil
}
