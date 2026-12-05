package daemon

import (
	"context"
	"encoding/json"
	"time"

	"github.com/go-faster/jx"
	"github.com/ogen-go/ogen/sse"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// replayPage is how many durable events a log replay reads at a time, so a
// long log is streamed without holding it all in memory.
const replayPage = 500

// sseRetryMs is the reconnect delay advisory the server puts on the first
// frame of every stream, for SSE clients that reconnect on their own.
const sseRetryMs = 3000

// eventWriter sends one event envelope to a single stream.
type eventWriter func(ctx context.Context, envelope protocol.EventEnvelope) error

// feedWriter and logWriter adapt the generated per-stream senders. Both put
// the reconnect advisory on the stream's first event: the generated sender
// always encodes an event's data, so a metadata-only frame cannot carry it.
func feedWriter(s protocol.GetEventsOKSender) eventWriter {
	first := true
	return func(ctx context.Context, envelope protocol.EventEnvelope) error {
		event := protocol.GetEventsOKEvent{ID: string(envelope.ID), Data: envelope}
		if first {
			event.Retry = protocol.NewOptInt(sseRetryMs)
			first = false
		}
		return s.Send(ctx, event)
	}
}

func logWriter(s protocol.GetSessionLogOKSender) eventWriter {
	first := true
	return func(ctx context.Context, envelope protocol.EventEnvelope) error {
		event := protocol.GetSessionLogOKEvent{ID: string(envelope.ID), Data: envelope}
		if first {
			event.Retry = protocol.NewOptInt(sseRetryMs)
			first = false
		}
		return s.Send(ctx, event)
	}
}

// keepAliveComment is the frame an idle stream sends to say it is alive.
const keepAliveComment = "keep-alive"

// feedKeepAlive and logKeepAlive keep an idle stream readable. The client
// fails a stream that stays silent for a few keep-alive intervals, so the
// comment has to keep coming while nothing else is being sent.
func (h *Handler) feedKeepAlive(ctx context.Context, s protocol.GetEventsOKSender) error {
	return sse.KeepAliveEvery(ctx, s, h.keepAlive, keepAliveComment)
}

func (h *Handler) logKeepAlive(ctx context.Context, s protocol.GetSessionLogOKSender) error {
	return sse.KeepAliveEvery(ctx, s, h.keepAlive, keepAliveComment)
}

// GetEvents implements GET /api/v1/events. The feed is volatile: it starts
// live, never replays, and ends when the subscriber falls too far behind.
func (h *Handler) GetEvents(ctx context.Context) (*protocol.GetEventsOK, error) {
	sub := h.store.SubscribeAll()
	closeWithRequest(ctx, sub)
	return &protocol.GetEventsOK{KeepAlive: h.feedKeepAlive, Events: func(ctx context.Context, s protocol.GetEventsOKSender) error {
		write := feedWriter(s)
		// A process that reconciled work left open by its predecessor
		// announces it on each new volatile feed, since the feed itself has no
		// replay. Clients use it as a hint to resync, not as state.
		if h.recovered {
			if err := write(ctx, controlEvent(protocol.EventServerRestarted, "",
				&protocol.ServerRestartedData{})); err != nil {
				return err
			}
		}
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-sub.Dropped():
				return nil
			case e, ok := <-sub.Events():
				if !ok {
					return nil
				}
				if err := write(ctx, envelopeOf(e)); err != nil {
					return err
				}
			}
		}
	}}, nil
}

// GetSessionLog implements GET /api/v1/sessions/{id}/log. It replays the
// durable events after `after`, emits exactly one log.synced carrying the
// log's own last sequence, and with `follow` then streams live events until
// the session is deleted or the subscriber falls too far behind. A client
// that asks for a sequence beyond the log learns so from that watermark.
func (h *Handler) GetSessionLog(ctx context.Context, params protocol.GetSessionLogParams) (*protocol.GetSessionLogOK, error) {
	id := string(params.ID)
	after := params.After.Or(0)

	// Subscribe before reading anything. An event committed after this point
	// is then either replayed from the log or delivered live, never neither.
	var sub *state.Subscription
	if params.Follow.Or(false) {
		sub = h.store.SubscribeSession(id)
		closeWithRequest(ctx, sub)
	}
	if _, err := h.store.GetSession(ctx, id); err != nil {
		if sub != nil {
			sub.Close()
		}
		return nil, notFound(err, "session_not_found", "session not found")
	}

	return &protocol.GetSessionLogOK{KeepAlive: h.logKeepAlive, Events: func(ctx context.Context, s protocol.GetSessionLogOKSender) error {
		write := logWriter(s)
		// The watermark is read once, before the replay. It bounds the replay
		// and is what log.synced reports: never a sequence the client asked
		// for. Events committed after this read arrive live.
		upto, err := h.store.Watermark(ctx, id)
		if err != nil {
			return err
		}
		if err := replayLog(ctx, write, h.store, id, after, upto); err != nil {
			return err
		}
		if err := write(ctx, controlEvent(protocol.EventLogSynced, id,
			&protocol.LogSyncedData{Watermark: upto})); err != nil {
			return err
		}
		if sub == nil {
			return nil
		}
		return followLog(ctx, write, sub, upto)
	}}, nil
}

// closeWithRequest ends a subscription when its request is over, whether the
// stream finished, the client left, or the stream never started.
func closeWithRequest(ctx context.Context, sub *state.Subscription) {
	go func() {
		<-ctx.Done()
		sub.Close()
	}()
}

// replayLog streams the durable events after seq and up to upto.
func replayLog(ctx context.Context, write eventWriter, store *state.Store, sessionID string, after, upto int64) error {
	for after < upto {
		events, err := store.ReadEvents(ctx, sessionID, after, upto, replayPage)
		if err != nil {
			return err
		}
		if len(events) == 0 {
			// Sequence numbers are contiguous, so an empty page inside the
			// log cannot happen. Stop rather than loop: the stream goes on
			// from the watermark, and a follower that missed an event sees
			// the gap and resyncs.
			return nil
		}
		for _, e := range events {
			if err := write(ctx, envelopeOf(e)); err != nil {
				return err
			}
		}
		after = events[len(events)-1].Seq
	}
	return nil
}

// followLog streams live events in sequence order. The log ends when the
// session is deleted or the subscriber falls too far behind; the client then
// resyncs from a sync read.
func followLog(ctx context.Context, write eventWriter, sub *state.Subscription, lastSeq int64) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-sub.Dropped():
			return nil
		case e, ok := <-sub.Events():
			if !ok {
				return nil
			}
			if e.Seq > 0 {
				if e.Seq <= lastSeq {
					continue // committed before the replay read it
				}
				lastSeq = e.Seq
			}
			// A transient event has no sequence and is delivered as it is
			// published; it never advances the watermark.
			if err := write(ctx, envelopeOf(e)); err != nil {
				return err
			}
			if e.Type == protocol.EventSessionDeleted {
				return nil // the log is gone; nothing more can arrive
			}
		}
	}
}

// envelopeOf assembles the wire envelope of a stored or transient event. A
// transient event has no sequence, so it carries no durable metadata.
func envelopeOf(e state.Event) protocol.EventEnvelope {
	envelope := protocol.EventEnvelope{
		ID:      protocol.ID(e.ID),
		Created: e.CreatedMs,
		Type:    e.Type,
		Data:    jx.Raw(e.Data),
	}
	if e.SessionID != "" {
		envelope.SessionID = protocol.NewOptID(protocol.ID(e.SessionID))
	}
	if e.WorkspaceID != "" {
		envelope.WorkspaceID = protocol.NewOptID(protocol.ID(e.WorkspaceID))
	}
	if e.Seq > 0 {
		envelope.Durable = protocol.NewOptDurableEventMeta(protocol.DurableEventMeta{
			AggregateID: protocol.ID(e.SessionID),
			Seq:         e.Seq,
			Version:     e.Version,
		})
	}
	return envelope
}

// controlEvent builds a stream-local event that is never stored in the log.
func controlEvent(eventType, sessionID string, data protocol.EventData) protocol.EventEnvelope {
	raw, err := json.Marshal(data)
	if err != nil {
		// EventData types are plain structs; encoding cannot fail.
		panic("daemon: encode control event: " + err.Error())
	}
	envelope := protocol.EventEnvelope{
		ID:      protocol.ID(protocol.NewID(protocol.PrefixEvent)),
		Created: time.Now().UnixMilli(),
		Type:    eventType,
		Data:    raw,
	}
	if sessionID != "" {
		envelope.SessionID = protocol.NewOptID(protocol.ID(sessionID))
	}
	return envelope
}
