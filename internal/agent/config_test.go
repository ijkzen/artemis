package agent_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// TestEachTurnPinsItsConfigRevision proves the runtime asks for a fresh
// revision at each turn boundary rather than freezing one for the whole
// execution. The resolver changes on every call, so the delivered events must
// carry different revisions.
func TestEachTurnPinsItsConfigRevision(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, workspace, session := openStore(t)
	var counter atomic.Int64
	runtime := startRuntime(t, store, fake.New(
		fake.Step{Deltas: []string{"first"}},
		fake.Step{Deltas: []string{"second"}},
	), func(options *agent.Options) {
		options.ConfigRevision = func(context.Context, string) string {
			return fmt.Sprintf("cfg_%d", counter.Add(1))
		}
	})
	subscription := store.SubscribeAll()
	defer subscription.Close()

	for _, text := range []string{"one", "two"} {
		if _, _, err := store.AdmitPrompt(ctx, session.ID,
			state.Prompt{Text: text, Delivery: protocol.InboxDeliverySteer}, state.DefaultInboxLimit); err != nil {
			t.Fatalf("AdmitPrompt: %v", err)
		}
	}
	runtime.Wake(ctx, session.ID, workspace.ID)
	waitTerminalExecution(t, store, session.ID)

	events := collect(t, subscription.Events(), 1)
	for events[len(events)-1].Type != protocol.EventExecutionSucceeded {
		events = append(events, collect(t, subscription.Events(), 1)...)
	}

	var startedRevision string
	var delivered []string
	for _, event := range events {
		switch event.Type {
		case protocol.EventExecutionStarted:
			data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
			if err != nil {
				t.Fatalf("decode execution.started: %v", err)
			}
			startedRevision = data.(*protocol.ExecutionStartedData).ConfigRevision
		case protocol.EventInboxDelivered:
			data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
			if err != nil {
				t.Fatalf("decode inbox.delivered: %v", err)
			}
			delivered = append(delivered, data.(*protocol.InboxDeliveredData).ConfigRevision)
		}
	}
	if startedRevision == "" {
		t.Error("execution.started has no configRevision")
	}
	if len(delivered) != 2 {
		t.Fatalf("inbox.delivered revisions = %v, want two turns", delivered)
	}
	if delivered[0] == delivered[1] {
		t.Errorf("both turns pinned %q; the next turn must resolve the new revision", delivered[0])
	}
	if startedRevision == delivered[0] {
		t.Errorf("execution start and first turn share %q; each boundary asks the resolver", startedRevision)
	}
}
