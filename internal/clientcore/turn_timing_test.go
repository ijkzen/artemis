package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// Live SSE delivery updates per-turn timing records on the projection, and a
// later sync snapshot plus copyProjection keeps them isolated from the owner's map.
func TestClientCoreTracksTurnTimingsAcrossLiveEventsAndSync(t *testing.T) {
	t.Parallel()
	fake := newFakeServer()
	sync := emptySync(protocol.ID(testSession))
	sync.TurnTimings = []protocol.TurnTiming{{
		ItemID: "item_0", MessageID: "msg_0",
		Status: protocol.ExecutionStatusRunning, Started: 1000,
	}}
	fake.setSync(protocol.ID(testSession), sync)
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	applyWithCreated := func(seq, at int64, typ string, data any) {
		ev := durableEvent(typ, data, protocol.ID(testSession), seq, protocol.EventVersion1)
		ev.Created = at
		fake.publishLog(protocol.ID(testSession), ev)
	}
	applyWithCreated(1, 2000, protocol.EventInboxConsumed, protocol.InboxConsumedData{ItemID: "item_0"})
	applyWithCreated(2, 2010, protocol.EventInboxEnqueued, protocol.InboxEnqueuedData{ItemID: "item_1", MessageID: "msg_1", Delivery: protocol.InboxDeliverySteer})
	applyWithCreated(3, 2050, protocol.EventInboxDelivered, protocol.InboxDeliveredData{ItemID: "item_1"})
	applyWithCreated(4, 3000, protocol.EventInboxConsumed, protocol.InboxConsumedData{ItemID: "item_1"})
	applyWithCreated(5, 3001, protocol.EventExecutionFailed, protocol.ExecutionFailedData{Code: "provider_error"})

	awaitCore(t, func() bool {
		proj, ok := server.Session(protocol.ID(testSession))
		return ok && len(proj.TurnTimings) == 2 &&
			proj.TurnTimings["msg_0"].Status == protocol.ExecutionStatusSucceeded &&
			proj.TurnTimings["msg_1"].Status == protocol.ExecutionStatusFailed
	}, "live per-turn timings to settle")

	proj, _ := server.Session(protocol.ID(testSession))
	if got := proj.TurnTimings["msg_0"]; got.Started != 1000 || got.Ended.Or(0) != 2000 {
		t.Fatalf("turn 0 timing = %+v", got)
	}
	if got := proj.TurnTimings["msg_1"]; got.Started != 2050 || got.Ended.Or(0) != 3001 {
		t.Fatalf("turn 1 timing = %+v", got)
	}
	// Mutating the returned copy's map never mutates the projection's own map.
	delete(proj.TurnTimings, "msg_1")
	again, _ := server.Session(protocol.ID(testSession))
	if _, ok := again.TurnTimings["msg_1"]; !ok {
		t.Fatal("copyProjection aliased the TurnTimings map")
	}
}
