package clientkit

import (
	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/protocol"
)

// EventBuffer holds the newest events of one stream within a count and a byte
// bound. It is the global feed's buffer during the initial sync: when more
// events arrive than the bounds allow, the oldest drop, since the per-session
// durable ledger still covers every durable event and the documented
// fast-path is a volatile convenience. An event larger than the whole byte
// bound is dropped at once. It is not safe for concurrent use; the owner
// holds its own lock.
type EventBuffer struct {
	count int
	bytes int64
	total int64
	items []feedItem
}

// feedItem is one buffered event with its encoded size, so the byte bound is
// a running total instead of a re-encode per append.
type feedItem struct {
	envelope protocol.EventEnvelope
	size     int64
}

// envelopeSize is an envelope's encoded size on the wire.
func envelopeSize(envelope protocol.EventEnvelope) int64 {
	enc := new(protocolEncoder)
	envelope.Encode(enc)
	return int64(len(enc.Bytes()))
}

// protocolEncoder is the concrete encoder type the wire shapes encode with.
type protocolEncoder = jx.Encoder

// NewEventBuffer returns a buffer holding at most count events and sizeBytes
// encoded bytes. A non-positive count or byte size means no bound of that
// kind.
func NewEventBuffer(count int, sizeBytes int64) *EventBuffer {
	return &EventBuffer{count: count, bytes: sizeBytes}
}

// Add appends an event, dropping the oldest buffered ones until the bounds
// hold again.
func (b *EventBuffer) Add(envelope protocol.EventEnvelope) {
	item := feedItem{envelope: envelope, size: envelopeSize(envelope)}
	b.items = append(b.items, item)
	b.total += item.size
	for len(b.items) > 0 && b.over() {
		b.total -= b.items[0].size
		b.items = b.items[1:]
	}
}

// over reports whether the buffer exceeds either bound. A single event larger
// than the whole byte bound is dropped rather than kept.
func (b *EventBuffer) over() bool {
	if b.count > 0 && len(b.items) > b.count {
		return true
	}
	if b.bytes > 0 && b.total > b.bytes {
		return true
	}
	return false
}

// Each hands the buffered events to fn in arrival order, oldest first.
func (b *EventBuffer) Each(fn func(protocol.EventEnvelope)) {
	for _, item := range b.items {
		fn(item.envelope)
	}
}

// Len reports how many events are buffered.
func (b *EventBuffer) Len() int { return len(b.items) }

// Bytes reports the encoded size of the buffered events.
func (b *EventBuffer) Bytes() int64 { return b.total }

// Reset drops every buffered event.
func (b *EventBuffer) Reset() {
	b.items = nil
	b.total = 0
}
