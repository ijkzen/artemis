package sdk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// Events follows the server's global event feed until the server closes the
// stream, it fails, or ctx is done. The feed is volatile: it starts live,
// never replays, and is never the ledger. To recover state after a
// disconnect, use SessionSync and SessionLog, or WatchSession.
//
// The iterator ends with the error that stopped the stream, if any. It does
// not reconnect: a caller that keeps reading it must decide for itself when a
// resync is due.
func (c *Client) Events(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
	return c.follow(ctx, "/api/v1/events", 0)
}

// SessionLog reads a session's durable events after seq. Without follow, the
// stream replays them, ends with one log.synced watermark, and closes. With
// follow, it then delivers new durable events alongside live transient events
// (such as message.delta and session.tool.progress, which carry no Durable
// meta and are never replayed) until the session is deleted or the stream
// fails.
//
// Transient message.delta / message.reasoning Text fields are contiguous text
// chunks: the server may coalesce adjacent provider deltas within a bounded
// window (default 30 ms, ADR-0035). Concatenating Text in receive order yields
// the exact streamed text, and buffered deltas are flushed before
// message.completed is emitted. Chunk boundaries/counts are therefore not a
// fixed 1-per-token contract; tool/permission/control events are not coalesced.
//
// The watermark is always the log's own last sequence. A caller that asked
// for a later sequence sees a smaller one here and learns that its position
// was beyond the log.
//
// The iterator ends with the error that stopped the stream, if any. It does
// not reconnect; WatchSession does.
func (c *Client) SessionLog(ctx context.Context, id protocol.ID, after int64, follow bool) iter.Seq2[protocol.EventEnvelope, error] {
	return c.follow(ctx, sessionLogPath(id, after, follow), 0)
}

// WatchOptions tunes WatchSession. The zero value is ready to use.
type WatchOptions struct {
	// OnSync receives every sync read before the log attaches: the first one
	// and each one after a reconnect. Events committed while disconnected are
	// reflected in the new sync read rather than replayed, so a caller that
	// wants gap-free state must apply each sync read it receives. Returning
	// an error ends the watch with it.
	OnSync func(ctx context.Context, sync *protocol.SessionSync) error
	// ReconnectBase and ReconnectMax bound the exponential backoff between
	// reconnect attempts. Zero uses 500 milliseconds and 30 seconds.
	ReconnectBase time.Duration
	ReconnectMax  time.Duration
	// HeartbeatTimeout fails a stream that sends nothing for this long. Zero
	// uses 45 seconds, three of the server's keep-alive intervals.
	HeartbeatTimeout time.Duration
}

// WatchSession follows a session without gaps. It performs a sync read,
// attaches the durable log at the read's watermark, and after any drop of the
// stream, a stall, or a gap, performs a fresh sync read and attaches again
// with backoff. Unknown event types are delivered and can be ignored.
//
// The watch ends with the error that stopped it: a non-retryable *APIError
// such as the session being gone, an *UnknownEventVersionError for a known
// event type at a version this SDK cannot interpret, or the context error.
// The session's session.deleted event ends it cleanly.
func (c *Client) WatchSession(ctx context.Context, id protocol.ID, opts WatchOptions) iter.Seq2[protocol.EventEnvelope, error] {
	base, max := opts.ReconnectBase, opts.ReconnectMax
	if base <= 0 {
		base = clientkit.DefaultBackoffBase
	}
	if max <= 0 {
		max = clientkit.DefaultBackoffMax
	}
	watcher := &clientkit.Watcher{
		Sync: func(ctx context.Context) (*protocol.SessionSync, error) {
			return c.SessionSync(ctx, id)
		},
		OpenStream: func(ctx context.Context, after int64) (*clientkit.EventStream, error) {
			return c.openStream(ctx, sessionLogPath(id, after, true), opts.HeartbeatTimeout)
		},
		OnSync:  opts.OnSync,
		Backoff: clientkit.NewBackoff(base, max),
	}
	return func(yield func(protocol.EventEnvelope, error) bool) {
		for envelope, err := range watcher.Watch(ctx) {
			if err != nil {
				err = c.publicWatchError(err)
			}
			if !yield(envelope, err) {
				return
			}
		}
	}
}

func (c *Client) follow(ctx context.Context, path string, heartbeat time.Duration) iter.Seq2[protocol.EventEnvelope, error] {
	return func(yield func(protocol.EventEnvelope, error) bool) {
		stream, err := c.openStream(ctx, path, heartbeat)
		if err != nil {
			yield(protocol.EventEnvelope{}, publicError(err))
			return
		}
		defer func() { _ = stream.Close() }()
		for {
			envelope, err := stream.Next()
			switch {
			case errors.Is(err, io.EOF):
				return // the server closed the stream
			case err != nil:
				if ctx.Err() != nil {
					yield(protocol.EventEnvelope{}, ctx.Err())
					return
				}
				yield(protocol.EventEnvelope{}, publicError(err))
				return
			}
			if !yield(envelope, nil) {
				return
			}
		}
	}
}

// openStream attaches to one event stream path.
func (c *Client) openStream(ctx context.Context, path string, heartbeat time.Duration) (*clientkit.EventStream, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("sdk: build stream request: %w", err)
	}
	return clientkit.OpenEventStream(ctx, c.http, req, heartbeat)
}

// publicWatchError converts a watcher failure into the SDK's public types.
func (c *Client) publicWatchError(err error) error {
	var unknown *clientkit.UnknownEventVersionError
	if errors.As(err, &unknown) {
		return &UnknownEventVersionError{EventType: unknown.EventType, Version: unknown.Version}
	}
	return publicError(err)
}

func sessionLogPath(id protocol.ID, after int64, follow bool) string {
	query := url.Values{"after": {strconv.FormatInt(after, 10)}}
	if follow {
		query.Set("follow", "true")
	}
	return "/api/v1/sessions/" + url.PathEscape(string(id)) + "/log?" + query.Encode()
}
