package protocol_test

import (
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// Multiple inbox items inside one execution keep distinct turn start/end times:
// turn-level durations never borrow the whole execution's wall clock.
func TestTurnTimingBookSplitsOneExecutionIntoPerTurnIntervals(t *testing.T) {
	t.Parallel()
	b := protocol.NewTurnTimingBook()
	apply := func(at int64, d protocol.EventData) { b.Apply(at, d) }
	apply(900, &protocol.InboxEnqueuedData{ItemID: "item1", MessageID: "msg1"})
	apply(1000, &protocol.ExecutionStartedData{})
	apply(1005, &protocol.InboxDeliveredData{ItemID: "item1", ExecutionID: "exec1"})
	apply(2500, &protocol.InboxConsumedData{ItemID: "item1"})
	apply(2600, &protocol.InboxEnqueuedData{ItemID: "item2", MessageID: "msg2"})
	apply(3000, &protocol.InboxDeliveredData{ItemID: "item2", ExecutionID: "exec1"})
	apply(6000, &protocol.InboxConsumedData{ItemID: "item2"})

	m := b.Map()
	first, second := m["msg1"], m["msg2"]
	if first.Started != 1005 || first.Ended.Or(0) != 2500 || first.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("first turn timing = %+v, want [1005, 2500] succeeded", first)
	}
	if second.Started != 3000 || second.Ended.Or(0) != 6000 || second.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("second turn timing = %+v, want [3000, 6000] succeeded", second)
	}
	// Snapshot restoration followed by an incremental event behaves identically
	// to an uninterrupted live book.
	restored := protocol.NewTurnTimingBookFromTimings(b.List())
	apply(7000, &protocol.InboxDeliveredData{ItemID: "item3", ExecutionID: "exec2"})
	restored.Apply(7000, &protocol.InboxDeliveredData{ItemID: "item3", ExecutionID: "exec2"})
	b.Apply(7100, &protocol.InboxConsumedData{ItemID: "item3"})
	restored.Apply(7100, &protocol.InboxConsumedData{ItemID: "item3"})
	if got, want := restored.List(), b.List(); !equalTimings(got, want) {
		t.Fatalf("restored book diverged from live book: %+v vs %+v", got, want)
	}
}

// The failed turn's batch consumes the inbox item immediately before
// `execution.failed`; only that turn becomes failed, while a later non-turn
// execution failure leaves completed turns alone.
func TestTurnTimingBookAttributesBatchFailureAndIgnoresLaterNonTurnFailure(t *testing.T) {
	t.Parallel()
	b := protocol.NewTurnTimingBook()
	b.Apply(1000, &protocol.InboxDeliveredData{ItemID: "item1", ExecutionID: "exec1"})
	b.Apply(2000, &protocol.InboxConsumedData{ItemID: "item1"})
	b.Apply(2010, &protocol.InboxDeliveredData{ItemID: "item2", ExecutionID: "exec1"})
	b.Apply(4000, &protocol.InboxConsumedData{ItemID: "item2"})
	b.Apply(4001, &protocol.ExecutionFailedData{Code: "provider_error"})
	b.Apply(5000, &protocol.ExecutionFailedData{Code: "internal_error"})

	m := b.Map()
	if m["item1"].Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("earlier successful turn marked failed: %+v", m["item1"])
	}
	if m["item2"].Status != protocol.ExecutionStatusFailed || m["item2"].Ended.Or(0) != 4001 {
		t.Fatalf("failed turn status = %+v, want failed at 4001", m["item2"])
	}
}

// An interrupted item returns to the inbox and is redelivered later: the new
// attempt resets start and clears ended so the idle pause between attempts is
// never billed as work time.
func TestTurnTimingBookRedeliveryStartsAFreshAttemptInterval(t *testing.T) {
	t.Parallel()
	b := protocol.NewTurnTimingBook()
	b.Apply(1000, &protocol.InboxDeliveredData{ItemID: "item1", ExecutionID: "exec1"})
	b.Apply(1800, &protocol.InboxResetData{ItemID: "item1"})
	b.Apply(1801, &protocol.ExecutionInterruptedData{Reason: protocol.InterruptReasonUser})
	if got := b.Map()["item1"]; got.Status != protocol.ExecutionStatusInterrupted || got.Ended.Or(0) != 1800 {
		t.Fatalf("interrupted timing = %+v", got)
	}
	b.Apply(60_000, &protocol.InboxDeliveredData{ItemID: "item1", ExecutionID: "exec2"})
	if got := b.Map()["item1"]; got.Status != protocol.ExecutionStatusRunning || got.Started != 60_000 {
		t.Fatalf("redelivered timing should be open at 60000: %+v", got)
	} else if _, ok := got.Ended.Get(); ok {
		t.Fatalf("redelivered running turn still carries ended: %+v", got)
	}
}

func equalTimings(a, b []protocol.TurnTiming) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ItemID != b[i].ItemID || a[i].Status != b[i].Status ||
			a[i].Started != b[i].Started || a[i].Ended.Or(-1) != b[i].Ended.Or(-1) {
			return false
		}
	}
	return true
}
