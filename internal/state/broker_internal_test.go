package state

import (
	"testing"
	"time"
)

// subscribe queues a subscriber with a small queue so overflow is cheap to reach.
func subscribe(t *testing.T, b *broker, sessionID string, queue int) *Subscription {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextID++
	sub := &Subscription{
		events:    make(chan Event, queue),
		dropped:   make(chan struct{}),
		broker:    b,
		id:        b.nextID,
		sessionID: sessionID,
	}
	if sessionID == "" {
		b.all[sub.id] = sub
	} else {
		if b.bySession[sessionID] == nil {
			b.bySession[sessionID] = map[uint64]*Subscription{}
		}
		b.bySession[sessionID][sub.id] = sub
	}
	return sub
}

func TestSlowSubscriberIsDroppedInsteadOfReplayedTo(t *testing.T) {
	t.Parallel()

	b := newBroker()
	slow := subscribe(t, b, "", 2)
	fast := subscribe(t, b, "", 2)

	// Fill the slow subscriber's queue. The fast one is drained as events
	// arrive, the slow one is not.
	b.publish([]Event{{Seq: 1}, {Seq: 2}})
	if got := <-fast.events; got.Seq != 1 {
		t.Fatalf("fast subscriber got seq %d, want 1", got.Seq)
	}

	// The next event overflows only the slow subscriber.
	b.publish([]Event{{Seq: 3}})
	select {
	case <-slow.dropped:
	case <-time.After(time.Second):
		t.Fatal("the slow subscriber was not dropped after overflowing its queue")
	}
	select {
	case <-fast.dropped:
		t.Fatal("the subscriber that keeps up was dropped too")
	default:
	}
	for _, want := range []int64{2, 3} {
		if got := <-fast.events; got.Seq != want {
			t.Errorf("fast subscriber got seq %d, want %d", got.Seq, want)
		}
	}

	// A dropped subscriber keeps what was buffered, never receives the event
	// that overflowed, and is not delivered to again.
	if got := <-slow.events; got.Seq != 1 {
		t.Errorf("slow subscriber got seq %d, want the buffered 1", got.Seq)
	}
	if got := <-slow.events; got.Seq != 2 {
		t.Errorf("slow subscriber got seq %d, want the buffered 2", got.Seq)
	}
	b.publish([]Event{{Seq: 4}})
	select {
	case got := <-slow.events:
		t.Fatalf("a dropped subscriber received seq %d", got.Seq)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestSessionSubscriberOnlyReceivesItsSession(t *testing.T) {
	t.Parallel()

	b := newBroker()
	first := subscribe(t, b, "ses_first", 4)
	second := subscribe(t, b, "ses_second", 4)
	every := subscribe(t, b, "", 4)

	b.publish([]Event{{SessionID: "ses_first", Seq: 1}, {SessionID: "ses_second", Seq: 1}})
	if got := <-first.events; got.SessionID != "ses_first" {
		t.Errorf("first subscriber got %q, want ses_first", got.SessionID)
	}
	if got := <-second.events; got.SessionID != "ses_second" {
		t.Errorf("second subscriber got %q, want ses_second", got.SessionID)
	}
	for _, want := range []string{"ses_first", "ses_second"} {
		if got := <-every.events; got.SessionID != want {
			t.Errorf("global subscriber got %q, want %q", got.SessionID, want)
		}
	}
	select {
	case got := <-first.events:
		t.Fatalf("first subscriber received %q, want nothing more", got.SessionID)
	case <-time.After(20 * time.Millisecond):
	}
}
