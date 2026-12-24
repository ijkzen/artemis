package daemon_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// GetSessionSync derives per-turn timings from the durable event log at the
// snapshot watermark, so two turns inside one execution carry their own start
// and end and reopening the SQLite store reproduces identical records.
func TestSessionSyncDerivesTurnTimingsFromDurableLog(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	handler := daemon.NewHandler(store, protocol.Meta{}, nil, nil, nil, false)

	admit := func(text string) *state.InboxItem {
		_, item, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
			Text: text, Delivery: protocol.InboxDeliveryQueue,
		}, 0)
		if err != nil {
			t.Fatalf("AdmitPrompt(%s): %v", text, err)
		}
		return item
	}
	item1 := admit("first prompt")
	item2 := admit("second prompt")

	input := func(typ string, data protocol.EventData) state.EventInput {
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatalf("marshal %T: %v", data, err)
		}
		return state.EventInput{Type: typ, Version: protocol.EventVersion1, Data: raw}
	}
	appendBatch := func(inputs ...state.EventInput) []state.Event {
		events, err := store.AppendBatch(ctx, session.ID, inputs...)
		if err != nil {
			t.Fatalf("AppendBatch: %v", err)
		}
		return events
	}

	exec1 := "exec_" + item1.ID
	appendBatch(input(protocol.EventExecutionStarted, &protocol.ExecutionStartedData{}))
	delivered1 := appendBatch(input(protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item1.ID, ExecutionID: exec1}))[0]
	consumed1 := appendBatch(input(protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: item1.ID}))[0]
	delivered2 := appendBatch(input(protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item2.ID, ExecutionID: exec1}))[0]
	failedBatch := appendBatch(
		input(protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: item2.ID}),
		input(protocol.EventExecutionFailed, &protocol.ExecutionFailedData{Code: "provider_error"}),
	)
	consumed2 := failedBatch[0]
	terminalFailed := failedBatch[1]

	// Events appended after a snapshot watermark are not folded into it: item 2's
	// delivery sits strictly after turn 1's consumption.
	if delivered2.Seq <= consumed1.Seq || consumed2.Seq >= terminalFailed.Seq {
		t.Fatalf("unexpected event order: delivered2=%d consumed1=%d consumed2=%d failed=%d", delivered2.Seq, consumed1.Seq, consumed2.Seq, terminalFailed.Seq)
	}

	readSync := func(h *daemon.Handler) *protocol.SessionSync {
		sync, err := h.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: protocol.ID(session.ID)})
		if err != nil {
			t.Fatalf("GetSessionSync: %v", err)
		}
		return sync
	}
	find := func(timings []protocol.TurnTiming, itemID string) *protocol.TurnTiming {
		for i := range timings {
			if timings[i].ItemID == protocol.ID(itemID) {
				return &timings[i]
			}
		}
		return nil
	}

	sync := readSync(handler)
	if len(sync.TurnTimings) != 2 {
		t.Fatalf("turnTimings count = %d, want 2", len(sync.TurnTimings))
	}
	t1 := find(sync.TurnTimings, item1.ID)
	t2 := find(sync.TurnTimings, item2.ID)
	if t1 == nil || t2 == nil {
		t.Fatalf("missing item timings: %+v", sync.TurnTimings)
	}
	if t1.MessageID != protocol.ID(item1.MessageID) || t1.Started != delivered1.CreatedMs || t1.Ended.Or(0) != consumed1.CreatedMs || t1.Status != protocol.ExecutionStatusSucceeded {
		t.Errorf("turn 1 timing = %+v", *t1)
	}
	if t2.Started != delivered2.CreatedMs || t2.Ended.Or(0) != terminalFailed.CreatedMs || t2.Status != protocol.ExecutionStatusFailed {
		t.Errorf("turn 2 timing = %+v, failed batch events=%+v", *t2, failedBatch)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen state.Open: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	handler2 := daemon.NewHandler(reopened, protocol.Meta{}, nil, nil, nil, false)
	sync2 := readSync(handler2)
	if len(sync2.TurnTimings) != 2 {
		t.Fatalf("reopened turnTimings = %+v", sync2.TurnTimings)
	}
	t1b := find(sync2.TurnTimings, item1.ID)
	t2b := find(sync2.TurnTimings, item2.ID)
	if t1b == nil || t2b == nil || t1b.Started != t1.Started || t1b.Ended.Or(0) != t1.Ended.Or(0) ||
		t2b.Started != t2.Started || t2b.Ended.Or(0) != t2.Ended.Or(0) || t2b.Status != t2.Status {
		t.Fatalf("timings changed after reopen: %+v vs %+v", sync.TurnTimings, sync2.TurnTimings)
	}
}
