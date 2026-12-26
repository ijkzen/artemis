package clientkit

import (
	"context"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// ErrNotLive reports a manual list refresh attempted while the connection
// is neither live nor degraded (or lost its lifetime mid-refresh).
var ErrNotLive = errors.New("clientkit: list refresh needs a live or degraded connection")

// RefreshLists reads every workspace and session summary page now and
// delivers them through the same hooks as the connect handshake, for a
// pull-to-refresh gesture on a running connection. It does not tear down
// streams or change the connection state.
//
// While the lists load, global feed events buffer in a bounded EventBuffer
// and are delivered before the lists, mirroring the handshake's ordering so a
// snapshot supersedes the buffered events rather than overwriting newer ones
// that arrived after them. The buffer is always released — on success, fetch
// failure, or lifetime change — so live delivery never stays paused.
func (c *Connection) RefreshLists(ctx context.Context) error {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	c.mu.Lock()
	if c.closed || (c.state != StateLive && c.state != StateDegraded) || c.epochCtx == nil {
		c.mu.Unlock()
		return ErrNotLive
	}
	epochCtx := c.epochCtx
	gen := c.gen
	buf := NewEventBuffer(c.fastPathCount, c.fastPathBytes)
	c.feedBuffering = true
	c.feedBuf = buf
	c.mu.Unlock()

	workspaces, listErr := c.fetchWorkspaces(ctx)
	var summaries *protocol.SessionList
	if listErr == nil {
		summaries, listErr = c.fetchSessions(ctx)
	}

	events, current := c.stopRefreshBuffer(buf, gen, epochCtx)
	if !current {
		if listErr != nil {
			return fmt.Errorf("clientkit: refresh lists: %w", listErr)
		}
		return ErrNotLive
	}

	// Replay what the feed carried during the reads before the snapshots,
	// matching the connect handshake's ordering rule.
	if hook := c.cfg.Hooks.OnEvent; hook != nil {
		for _, envelope := range events {
			hook(epochCtx, envelope)
		}
	}
	if listErr != nil {
		return fmt.Errorf("clientkit: refresh lists: %w", listErr)
	}
	if hook := c.cfg.Hooks.OnWorkspaces; hook != nil {
		hook(epochCtx, workspaces)
	}
	if hook := c.cfg.Hooks.OnSummaries; hook != nil {
		hook(epochCtx, summaries)
	}
	return nil
}

// stopRefreshBuffer detaches buf from live feed delivery and collects what it
// holds. The detached state is only cleared when buf is still the connection's
// current buffer: a reconnect or clearStreams in the meantime already replaced
// it, and its successor's buffer must not be touched. current reports whether
// the caller's lifetime is still the running one and epochCtx still valid.
func (c *Connection) stopRefreshBuffer(buf *EventBuffer, gen uint64, epochCtx context.Context) (events []protocol.EventEnvelope, current bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.feedBuf != buf {
		return nil, false
	}
	c.feedBuffering = false
	c.feedBuf = nil
	events = make([]protocol.EventEnvelope, 0, buf.Len())
	buf.Each(func(envelope protocol.EventEnvelope) {
		events = append(events, envelope)
	})
	return events, c.gen == gen && c.epochCtx == epochCtx && epochCtx.Err() == nil
}
