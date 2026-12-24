package state

import (
	"context"
	"testing"
)

// TestSubQueueAllocatesOnDemandAndReleases protects the queue's memory
// contract: a fresh subscription allocates no blocks, blocks are allocated as
// events arrive, consumed slots are freed, the ring handles a partially
// consumed head block at the exact queue bound, and drain/drop/Close release
// every block and the per-session broker map entry.
func TestSubQueueAllocatesOnDemandAndReleases(t *testing.T) {
	t.Parallel()

	b := newBroker()
	sub := b.subscribe("")
	t.Cleanup(sub.Close)
	if sub.q.used != 0 {
		t.Fatalf("fresh subscription used = %d, want 0", sub.q.used)
	}
	for i, blk := range sub.q.blocks {
		if blk != nil {
			t.Fatalf("fresh subscription allocated block %d", i)
		}
	}

	// Publish 300 events (three blocks), then drain and check FIFO and that
	// consumed blocks are released as the head advances and at empty.
	events := make([]Event, 300)
	for i := range events {
		events[i] = Event{ID: "evt", Data: make([]byte, 64)}
	}
	b.publish(events)
	if sub.q.used != 300 {
		t.Fatalf("used after publish = %d, want 300", sub.q.used)
	}
	if got := allocatedBlocks(sub); got != 3 {
		t.Fatalf("allocated blocks = %d, want 3", got)
	}
	ctx := context.Background()
	for i := range events {
		e, ok := sub.Recv(ctx)
		if !ok {
			t.Fatalf("Recv %d = closed/dropped", i)
		}
		if e.ID != "evt" {
			t.Fatalf("Recv %d ID = %q, want evt", i, e.ID)
		}
		if i == subBlockSize-1 {
			if got := allocatedBlocks(sub); got != 2 {
				t.Fatalf("allocated blocks after consuming first block = %d, want 2", got)
			}
			if sub.q.headBlock != 1 || sub.q.headOff != 0 {
				t.Fatalf("head = block %d offset %d, want block 1 offset 0", sub.q.headBlock, sub.q.headOff)
			}
		}
	}
	if sub.q.used != 0 || sub.q.headBlock != 0 || sub.q.headOff != 0 {
		t.Fatalf("after drain used=%d head=%d:%d, want 0/0:0", sub.q.used, sub.q.headBlock, sub.q.headOff)
	}
	if got := allocatedBlocks(sub); got != 0 {
		t.Fatalf("blocks retained after drain = %d, want 0", got)
	}

	// Fill to the bound with a partially consumed head block: the exact bound
	// must fit across the ring without dropping, and the next event drops.
	b.publish(makeEvents(10))
	if _, ok := sub.Recv(ctx); !ok {
		t.Fatal("Recv of first partial-head event failed")
	}
	if sub.q.headBlock != 0 || sub.q.headOff != 1 {
		t.Fatalf("head = block %d offset %d, want block 0 offset 1", sub.q.headBlock, sub.q.headOff)
	}
	b.publish(makeEvents(SubscriberQueue - 9))
	if sub.q.used != SubscriberQueue {
		t.Fatalf("used = %d, want %d", sub.q.used, SubscriberQueue)
	}
	if got := allocatedBlocks(sub); got != subBlockRing-1 {
		t.Fatalf("allocated blocks at full bound = %d, want %d", got, subBlockRing-1)
	}
	select {
	case <-sub.dropped:
		t.Fatal("dropped at exactly SubscriberQueue events")
	default:
	}
	b.publish(makeEvents(1))
	select {
	case <-sub.dropped:
	default:
		t.Fatal("not dropped after SubscriberQueue+1 events")
	}
	select {
	case <-sub.done:
	default:
		t.Fatal("done not closed on drop")
	}
	if sub.q.used != 0 {
		t.Fatalf("used after drop = %d, want 0", sub.q.used)
	}
	if got := allocatedBlocks(sub); got != 0 {
		t.Fatalf("blocks retained after drop = %d, want 0", got)
	}
	sub.Close() // idempotent after drop

	// Close releases queued blocks and the now-empty per-session map entry,
	// while leaving Dropped open.
	sessionSub := b.subscribe("ses_test")
	b.publish([]Event{{SessionID: "ses_test"}, {SessionID: "ses_test"}})
	if sessionSub.q.used != 2 {
		t.Fatalf("session subscription used = %d, want 2", sessionSub.q.used)
	}
	sessionSub.Close()
	if sessionSub.q.used != 0 || allocatedBlocks(sessionSub) != 0 {
		t.Fatalf("session subscription retained queue after Close: used=%d blocks=%d",
			sessionSub.q.used, allocatedBlocks(sessionSub))
	}
	if !sessionSub.closed {
		t.Fatal("subscription not marked closed")
	}
	select {
	case <-sessionSub.done:
	default:
		t.Fatal("done not closed on Close")
	}
	select {
	case <-sessionSub.dropped:
		t.Fatal("Close closed dropped")
	default:
	}
	if _, ok := b.bySession["ses_test"]; ok {
		t.Fatal("empty per-session subscriber map retained after last Close")
	}
	if len(b.all) != 0 {
		t.Fatalf("global subscriber map retained %d entries", len(b.all))
	}
}

func allocatedBlocks(sub *Subscription) int {
	n := 0
	for _, blk := range sub.q.blocks {
		if blk != nil {
			n++
		}
	}
	return n
}

func makeEvents(n int) []Event {
	events := make([]Event, n)
	for i := range events {
		events[i] = Event{ID: "evt"}
	}
	return events
}
