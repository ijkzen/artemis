package protocol

import (
	"sort"
)

// IsTurnTimingEvent reports whether an event type participates in turn timing
// derivation, so callers can skip decoding unrelated events (especially
// high-frequency message deltas).
func IsTurnTimingEvent(eventType string) bool {
	switch eventType {
	case EventInboxEnqueued, EventInboxDelivered, EventInboxConsumed,
		EventInboxReset, EventInboxRemoved, EventExecutionStarted,
		EventExecutionSucceeded, EventExecutionFailed, EventExecutionInterrupted:
		return true
	}
	return false
}

// TurnTimingBook folds the durable inbox-delivery and execution-boundary events
// into one wall-clock timing record per delivered turn. The server replays the
// log with it for SessionSync and clients advance the same book on live SSE
// events, so cold sync and incremental state derive turn timing from one rule.
//
// A session executes at most one inbox item at a time. `inbox.delivered` opens a
// turn attempt, `inbox.consumed` closes it successfully, and `execution.interrupted`
// marks the turn interrupted — whether it follows `inbox.consumed` (user stop
// consumes the started item so its prompt stays in the transcript and never
// re-runs) or closes an open item after `inbox.reset` (crash/inactivity redelivery).
// `inbox.reset` itself also closes an interrupted attempt for compatibility with
// older logs. A failed turn's AppendBatch writes `inbox.consumed` immediately
// before `execution.failed`, so `execution.failed` first closes an open turn if
// one is still open and otherwise attributes the failure to the item consumed
// just before it — never to an earlier turn.
type TurnTimingBook struct {
	byItem        map[string]TurnTiming
	itemMsg       map[string]ID
	openItem      string
	lastClosed    string
	lastClosedHad bool
}

// NewTurnTimingBook returns an empty book.
func NewTurnTimingBook() *TurnTimingBook {
	return &TurnTimingBook{
		byItem:  make(map[string]TurnTiming),
		itemMsg: make(map[string]ID),
	}
}

// NewTurnTimingBookFromTimings restores a book from a sync snapshot so later
// incremental events (including `inbox.consumed` for a turn already open at
// sync time) continue to update the right records.
func NewTurnTimingBookFromTimings(timings []TurnTiming) *TurnTimingBook {
	b := NewTurnTimingBook()
	for _, t := range timings {
		b.byItem[string(t.ItemID)] = t
		b.itemMsg[string(t.ItemID)] = t.MessageID
		if t.Status == ExecutionStatusRunning {
			b.openItem = string(t.ItemID)
		}
	}
	return b
}

// Apply folds one event payload; createdMs is the durable event's envelope
// timestamp (server CreatedMs). Non-timing events are ignored.
func (b *TurnTimingBook) Apply(createdMs int64, data EventData) {
	if b == nil {
		return
	}
	if b.byItem == nil {
		b.byItem = make(map[string]TurnTiming)
	}
	if b.itemMsg == nil {
		b.itemMsg = make(map[string]ID)
	}
	switch p := data.(type) {
	case *InboxEnqueuedData:
		b.itemMsg[p.ItemID] = ID(p.MessageID)
	case *ExecutionStartedData:
		b.openItem = ""
		b.lastClosed = ""
		b.lastClosedHad = false
	case *InboxDeliveredData:
		itemID := p.ItemID
		if b.openItem != "" && b.openItem != itemID {
			b.closeItem(b.openItem, ExecutionStatusInterrupted, createdMs)
		}
		msgID := b.itemMsg[itemID]
		if msgID == "" {
			// Items and their user message carry the same ID on the wire; the
			// enqueued event mapping above is the exact lookup when present.
			msgID = ID(itemID)
		}
		b.byItem[itemID] = TurnTiming{
			ItemID:    ID(itemID),
			MessageID: msgID,
			Status:    ExecutionStatusRunning,
			Started:   createdMs,
		}
		b.openItem = itemID
		b.lastClosed = ""
		b.lastClosedHad = false
	case *InboxConsumedData:
		itemID := p.ItemID
		b.closeItem(itemID, ExecutionStatusSucceeded, createdMs)
		if b.openItem == itemID {
			b.openItem = ""
		}
		b.lastClosed = itemID
		b.lastClosedHad = true
	case *InboxResetData:
		itemID := p.ItemID
		b.closeItem(itemID, ExecutionStatusInterrupted, createdMs)
		if b.openItem == itemID {
			b.openItem = ""
		}
		b.lastClosed = itemID
		b.lastClosedHad = true
	case *InboxRemovedData:
		itemID := p.ItemID
		if b.openItem != itemID {
			delete(b.byItem, itemID)
			delete(b.itemMsg, itemID)
		}
	case *ExecutionFailedData:
		switch {
		case b.openItem != "":
			b.closeItem(b.openItem, ExecutionStatusFailed, createdMs)
			b.openItem = ""
		case b.lastClosedHad:
			if t, ok := b.byItem[b.lastClosed]; ok && t.Status == ExecutionStatusSucceeded {
				b.closeItem(b.lastClosed, ExecutionStatusFailed, createdMs)
			}
		}
		b.lastClosed = ""
		b.lastClosedHad = false
	case *ExecutionInterruptedData:
		switch {
		case b.openItem != "":
			b.closeItem(b.openItem, ExecutionStatusInterrupted, createdMs)
			b.openItem = ""
		case b.lastClosedHad:
			if t, ok := b.byItem[b.lastClosed]; ok && t.Status == ExecutionStatusSucceeded {
				b.closeItem(b.lastClosed, ExecutionStatusInterrupted, createdMs)
			}
		}
		b.lastClosed = ""
		b.lastClosedHad = false
	}
}

func (b *TurnTimingBook) closeItem(itemID string, status ExecutionStatus, createdMs int64) {
	t, ok := b.byItem[itemID]
	if !ok {
		// A consume/reset for an item delivered before this book started still
		// gets a closed record keyed by its own ID so clients see a terminal turn.
		msgID := b.itemMsg[itemID]
		if msgID == "" {
			msgID = ID(itemID)
		}
		t = TurnTiming{ItemID: ID(itemID), MessageID: msgID, Started: createdMs}
	}
	t.Status = status
	t.Ended = NewOptInt64(createdMs)
	b.byItem[itemID] = t
}

// List returns all timed turns, oldest start first (item ID breaks ties).
func (b *TurnTimingBook) List() []TurnTiming {
	if b == nil {
		return nil
	}
	out := make([]TurnTiming, 0, len(b.byItem))
	for _, t := range b.byItem {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Started != out[j].Started {
			return out[i].Started < out[j].Started
		}
		return out[i].ItemID < out[j].ItemID
	})
	return out
}

// Map returns a fresh map of timings keyed by the turn's user message ID.
func (b *TurnTimingBook) Map() map[string]TurnTiming {
	if b == nil || len(b.byItem) == 0 {
		return nil
	}
	out := make(map[string]TurnTiming, len(b.byItem))
	for _, t := range b.byItem {
		out[string(t.MessageID)] = t
	}
	return out
}
