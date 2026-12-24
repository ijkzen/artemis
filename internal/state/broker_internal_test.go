package state

import (
	"context"
	"testing"
	"time"
)

func TestSlowSubscriberIsDroppedInsteadOfReplayedTo(t *testing.T) {
	t.Parallel()

	b := newBroker()
	slow := b.subscribe("")
	fast := b.subscribe("")
	t.Cleanup(slow.Close)
	t.Cleanup(fast.Close)
	ctx := context.Background()

	// Fill the slow subscriber exactly to the bound while the fast one is
	// drained on every publish: the bound itself must not drop, and the fast
	// subscriber must stay healthy.
	for seq := int64(1); seq <= SubscriberQueue; seq++ {
		b.publish([]Event{{Seq: seq}})
		got, ok := fast.Recv(ctx)
		if !ok || got.Seq != seq {
			t.Fatalf("fast subscriber got seq %d (ok=%v), want %d", got.Seq, ok, seq)
		}
		select {
		case <-slow.dropped:
			t.Fatalf("slow subscriber dropped at seq %d, want drop only beyond %d", seq, SubscriberQueue)
		default:
		}
	}

	// The next event overflows only the slow subscriber.
	b.publish([]Event{{Seq: SubscriberQueue + 1}})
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
	got, ok := fast.Recv(ctx)
	if !ok || got.Seq != SubscriberQueue+1 {
		t.Fatalf("fast subscriber got seq %d (ok=%v), want %d", got.Seq, ok, SubscriberQueue+1)
	}

	// A dropped subscriber's buffered queue is released, it never receives the
	// event that overflowed, and it is not delivered to again.
	if _, ok := slow.Recv(ctx); ok {
		t.Fatal("a dropped subscriber delivered a buffered event")
	}
	b.publish([]Event{{Seq: SubscriberQueue + 2}})
	if _, ok := slow.Recv(ctx); ok {
		t.Fatal("a dropped subscriber received an event")
	}
	got, ok = fast.Recv(ctx)
	if !ok || got.Seq != SubscriberQueue+2 {
		t.Fatalf("fast subscriber got seq %d (ok=%v), want %d", got.Seq, ok, SubscriberQueue+2)
	}
}

func TestSessionSubscriberOnlyReceivesItsSession(t *testing.T) {
	t.Parallel()

	b := newBroker()
	first := b.subscribe("ses_first")
	second := b.subscribe("ses_second")
	every := b.subscribe("")
	t.Cleanup(first.Close)
	t.Cleanup(second.Close)
	t.Cleanup(every.Close)
	ctx := context.Background()

	b.publish([]Event{{SessionID: "ses_first", Seq: 1}, {SessionID: "ses_second", Seq: 1}})
	if got, ok := first.Recv(ctx); !ok || got.SessionID != "ses_first" {
		t.Errorf("first subscriber got %q (ok=%v), want ses_first", got.SessionID, ok)
	}
	if got, ok := second.Recv(ctx); !ok || got.SessionID != "ses_second" {
		t.Errorf("second subscriber got %q (ok=%v), want ses_second", got.SessionID, ok)
	}
	for _, want := range []string{"ses_first", "ses_second"} {
		if got, ok := every.Recv(ctx); !ok || got.SessionID != want {
			t.Errorf("global subscriber got %q (ok=%v), want %q", got.SessionID, ok, want)
		}
	}

	waitCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if got, ok := first.Recv(waitCtx); ok {
		t.Fatalf("first subscriber received %q, want nothing more", got.SessionID)
	}
	if waitCtx.Err() == nil {
		t.Fatal("first subscriber's Recv returned false without waiting for ctx")
	}
}
