package state

import (
	"context"
	"sync"
	"time"

	"github.com/ijkzen/artemis/protocol"
)

// SubscriberQueue bounds the events buffered for one subscriber. A subscriber
// that falls further behind is dropped instead of delaying writers or being
// replayed to; it must resync from the durable log.
const SubscriberQueue = 4096

// A subscription queues into fixed-size blocks allocated on demand, so an idle
// subscription holds no queue heap at all while an active one still pays O(1)
// amortised append/pop. The ring holds enough block pointers for a partially
// consumed head block plus SubscriberQueue more events.
const (
	subBlockSize = 128
	subBlockRing = SubscriberQueue/subBlockSize + 2
)

type subBlock struct {
	events [subBlockSize]Event
}

// subQueue is a FIFO of events backed by lazily allocated blocks. All fields
// are protected by the owning broker's mu.
type subQueue struct {
	blocks    [subBlockRing]*subBlock
	headBlock int // ring index of the block holding the oldest event
	headOff   int // offset within blocks[headBlock] of the oldest event
	used      int // number of queued events
}

// push appends e at the tail. It reports false when the queue already holds
// SubscriberQueue events; the caller drops the subscription.
func (q *subQueue) push(e Event) bool {
	if q.used >= SubscriberQueue {
		return false
	}
	idx := (q.headBlock + (q.headOff+q.used)/subBlockSize) % subBlockRing
	off := (q.headOff + q.used) % subBlockSize
	blk := q.blocks[idx]
	if blk == nil {
		blk = &subBlock{}
		q.blocks[idx] = blk
	}
	blk.events[off] = e
	q.used++
	return true
}

// pop removes and returns the oldest event. Consumed slots are zeroed so a
// large Event.Data does not linger behind the queue head, and the last pop
// releases every block so an idle subscription holds no queue memory.
func (q *subQueue) pop() (Event, bool) {
	if q.used == 0 {
		return Event{}, false
	}
	blk := q.blocks[q.headBlock]
	e := blk.events[q.headOff]
	blk.events[q.headOff] = Event{}
	q.headOff++
	q.used--
	if q.used == 0 {
		q.release()
	} else if q.headOff == subBlockSize {
		q.blocks[q.headBlock] = nil
		q.headBlock = (q.headBlock + 1) % subBlockRing
		q.headOff = 0
	}
	return e, true
}

// release drops every allocated block and any events they still hold.
func (q *subQueue) release() {
	for i := range q.blocks {
		q.blocks[i] = nil
	}
	q.headBlock = 0
	q.headOff = 0
	q.used = 0
}

// Subscription delivers live events to one follower. Events are published
// only after their transaction commits, in sequence order, so a subscriber
// never sees an event that was rolled back and never sees a session's events
// out of order.
//
// Locking: the broker's mu guards the broker maps and every subscription's
// queue and lifecycle state; there is no second lock and Recv never holds mu
// while waiting. A waiter parks on wake (signalled after enqueue) or done
// (closed on drop or Close).
type Subscription struct {
	dropped      chan struct{} // closed only on overflow drop, never on Close
	done         chan struct{} // closed on drop or Close, unblocks Recv waiters
	wake         chan struct{} // lazily allocated, cap 1, signals an enqueued event
	broker       *broker
	id           uint64
	sessionID    string // empty matches every session
	q            subQueue
	closed       bool // protected by broker.mu
	droppedState bool // protected by broker.mu
}

// Recv removes and returns the oldest queued event, blocking while the queue
// is empty until one arrives, the subscription is closed, it is dropped for
// falling SubscriberQueue events behind, or ctx is done.
//
// It returns (Event{}, false) when ctx is done, when the subscription is
// closed, or when it was dropped. On drop or Close the buffered queue is
// released immediately, so Recv never returns queued events afterwards.
func (s *Subscription) Recv(ctx context.Context) (Event, bool) {
	if ctx.Err() != nil {
		return Event{}, false
	}
	b := s.broker
	for {
		b.mu.Lock()
		if e, ok := s.q.pop(); ok {
			// Wake another waiter if one exists and events remain.
			if s.q.used > 0 {
				s.notifyLocked()
			}
			b.mu.Unlock()
			return e, true
		}
		if s.closed || s.droppedState {
			b.mu.Unlock()
			return Event{}, false
		}
		if s.wake == nil {
			s.wake = make(chan struct{}, 1)
		}
		wake := s.wake
		b.mu.Unlock()

		select {
		case <-wake:
		case <-s.done:
		case <-ctx.Done():
			return Event{}, false
		}
	}
}

// notifyLocked wakes a Recv waiter that the queue has events. The caller holds
// broker.mu. Only a blocked Recv allocates wake, so a publisher never allocates
// for a subscriber nobody is reading.
func (s *Subscription) notifyLocked() {
	if s.wake == nil {
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Dropped is closed when the subscriber fell more than SubscriberQueue events
// behind and missed some. Its buffered queue is released and Recv returns
// false; the stream is no longer complete, so resync from the durable log.
// Dropped stays open when the subscription is closed normally.
func (s *Subscription) Dropped() <-chan struct{} {
	return s.dropped
}

// Close ends the subscription. It is idempotent; queued events are released
// and a goroutine blocked in Recv returns false.
func (s *Subscription) Close() {
	s.broker.unsubscribe(s)
}

// SubscribeAll returns a subscription to every committed event. It never
// replays: events committed before the call are not delivered.
func (s *Store) SubscribeAll() *Subscription {
	return s.broker.subscribe("")
}

// SubscribeSession returns a subscription to the committed events of one
// session, in sequence order. It never replays: events committed before the
// call are not delivered, so a follower subscribes first and then reads the
// log it is missing.
func (s *Store) SubscribeSession(sessionID string) *Subscription {
	return s.broker.subscribe(sessionID)
}

// NewTransientEvent builds an event for live delivery only. It has no
// sequence and is never stored: subscribers receive it, a log replay does not.
func NewTransientEvent(eventType, sessionID, workspaceID string, version int64, data []byte) Event {
	return Event{
		ID:          protocol.NewID(protocol.PrefixEvent),
		SessionID:   sessionID,
		WorkspaceID: workspaceID,
		Type:        eventType,
		Version:     version,
		CreatedMs:   time.Now().UnixMilli(),
		Data:        data,
	}
}

// PublishTransient delivers events to live subscribers without storing them.
// They carry no durable sequence and are never replayed.
func (s *Store) PublishTransient(events ...Event) {
	s.broker.publish(events)
}

// broker is the in-process fan-out from committed events to subscribers.
type broker struct {
	mu        sync.Mutex
	nextID    uint64
	all       map[uint64]*Subscription
	bySession map[string]map[uint64]*Subscription
}

func newBroker() *broker {
	return &broker{all: map[uint64]*Subscription{}, bySession: map[string]map[uint64]*Subscription{}}
}

func (b *broker) subscribe(sessionID string) *Subscription {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.nextID++
	sub := &Subscription{
		dropped:   make(chan struct{}),
		done:      make(chan struct{}),
		broker:    b,
		id:        b.nextID,
		sessionID: sessionID,
	}
	if sessionID == "" {
		b.all[sub.id] = sub
	} else {
		subs := b.bySession[sessionID]
		if subs == nil {
			subs = map[uint64]*Subscription{}
			b.bySession[sessionID] = subs
		}
		subs[sub.id] = sub
	}
	return sub
}

func (b *broker) unsubscribe(sub *Subscription) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.remove(sub) {
		return // already closed or dropped
	}
	sub.closed = true
	sub.q.release()
	close(sub.done)
}

// remove detaches sub from its matching set, dropping the session's map when
// its last subscriber leaves. It reports whether sub was attached.
func (b *broker) remove(sub *Subscription) bool {
	if sub.sessionID == "" {
		if _, ok := b.all[sub.id]; !ok {
			return false
		}
		delete(b.all, sub.id)
		return true
	}
	subs := b.bySession[sub.sessionID]
	if _, ok := subs[sub.id]; !ok {
		return false
	}
	delete(subs, sub.id)
	if len(subs) == 0 {
		delete(b.bySession, sub.sessionID)
	}
	return true
}

// publish delivers events to matching subscribers in order. It never blocks:
// a full queue drops that subscriber, and only that subscriber.
func (b *broker) publish(events []Event) {
	if len(events) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range events {
		b.deliver(e, b.all)
		b.deliver(e, b.bySession[e.SessionID])
	}
}

func (b *broker) deliver(e Event, subs map[uint64]*Subscription) {
	for _, sub := range subs {
		if sub.q.push(e) {
			sub.notifyLocked()
			continue
		}
		if !b.remove(sub) {
			continue // already closed or dropped
		}
		sub.droppedState = true
		sub.q.release()
		close(sub.dropped)
		close(sub.done)
	}
}
