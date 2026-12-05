package state

import (
	"sync"
	"time"

	"github.com/ijkzen/artemis/protocol"
)

// SubscriberQueue bounds the events buffered for one subscriber. A subscriber
// that falls further behind is dropped instead of delaying writers or being
// replayed to; it must resync from the durable log.
const SubscriberQueue = 4096

// Subscription delivers live events to one follower. Events are published
// only after their transaction commits, in sequence order, so a subscriber
// never sees an event that was rolled back and never sees a session's events
// out of order.
type Subscription struct {
	events    chan Event
	dropped   chan struct{}
	dropOnce  sync.Once
	broker    *broker
	id        uint64
	sessionID string // empty matches every session
}

// Events returns the stream of live events. Close closes it.
func (s *Subscription) Events() <-chan Event {
	return s.events
}

// Dropped is closed when the subscriber fell SubscriberQueue events behind
// and missed some. The buffered events are still readable, but the stream is
// no longer complete; resync instead of continuing.
func (s *Subscription) Dropped() <-chan struct{} {
	return s.dropped
}

// Close ends the subscription. It is idempotent.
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
		events:    make(chan Event, SubscriberQueue),
		dropped:   make(chan struct{}),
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
	close(sub.events)
}

// remove detaches sub from its matching set. It reports whether sub was attached.
func (b *broker) remove(sub *Subscription) bool {
	subs := b.all
	if sub.sessionID != "" {
		subs = b.bySession[sub.sessionID]
	}
	if _, ok := subs[sub.id]; !ok {
		return false
	}
	delete(subs, sub.id)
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
		select {
		case sub.events <- e:
		default:
			b.remove(sub)
			sub.dropOnce.Do(func() { close(sub.dropped) })
		}
	}
}
