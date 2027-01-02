package protocol_test

import (
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// Invariant: consuming an item in a user-stop batch and closing it with
// execution.interrupted attributes Interrupted (not Succeeded, and not an
// unrelated earlier turn) to the item that just stopped, with the
// interrupted event's timestamp as Ended.
func TestTurnTimingBookConsumeThenInterruptedMarksOnlyThatTurn(t *testing.T) {
	t.Parallel()
	b := protocol.NewTurnTimingBook()
	b.Apply(1000, &protocol.InboxDeliveredData{ItemID: "item1", ExecutionID: "exec1"})
	b.Apply(2000, &protocol.InboxConsumedData{ItemID: "item1"})
	b.Apply(2000, &protocol.ExecutionInterruptedData{Reason: protocol.InterruptReasonUser})

	// Earlier completed turn before item1: must never be relabelled.
	b2 := protocol.NewTurnTimingBook()
	b2.Apply(500, &protocol.InboxDeliveredData{ItemID: "prev", ExecutionID: "exec0"})
	b2.Apply(900, &protocol.InboxConsumedData{ItemID: "prev"})
	b2.Apply(1000, &protocol.InboxDeliveredData{ItemID: "item1", ExecutionID: "exec1"})
	b2.Apply(1800, &protocol.InboxConsumedData{ItemID: "item1"})
	b2.Apply(1801, &protocol.ExecutionInterruptedData{Reason: protocol.InterruptReasonUser})

	got := b2.Map()
	if got["item1"].Status != protocol.ExecutionStatusInterrupted || got["item1"].Ended.Or(0) != 1801 {
		t.Errorf("item1 timing = %+v, want interrupted at 1801", got["item1"])
	}
	if got["prev"].Status != protocol.ExecutionStatusSucceeded || got["prev"].Ended.Or(0) != 900 {
		t.Errorf("previous turn touched by later interrupt: %+v", got["prev"])
	}
	if m := b.Map(); m["item1"].Status != protocol.ExecutionStatusInterrupted {
		t.Errorf("batch case item1 = %+v, want interrupted", m["item1"])
	}

	// Open item without consume also closes interrupted.
	b3 := protocol.NewTurnTimingBook()
	b3.Apply(100, &protocol.InboxDeliveredData{ItemID: "open1", ExecutionID: "exec9"})
	b3.Apply(250, &protocol.ExecutionInterruptedData{Reason: protocol.InterruptReasonUser})
	if tm := b3.Map()["open1"]; tm.Status != protocol.ExecutionStatusInterrupted || tm.Ended.Or(0) != 250 {
		t.Errorf("open item interrupted = %+v, want interrupted at 250", tm)
	}
}
