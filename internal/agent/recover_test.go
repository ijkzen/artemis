package agent_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// openStore opens a temporary state directory and returns it with a workspace
// and one session.
func openStore(t *testing.T) (*state.Store, *state.Workspace, *state.Session) {
	t.Helper()
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(context.Background(), workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return store, workspace, session
}

func eventInput(t *testing.T, eventType string, data protocol.EventData) state.EventInput {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("encode %s: %v", eventType, err)
	}
	return state.EventInput{Type: eventType, Version: protocol.EventVersion1, Data: raw}
}

// collect reads n events from a subscription.
func collect(t *testing.T, events <-chan state.Event, n int) []state.Event {
	t.Helper()
	got := make([]state.Event, 0, n)
	deadline := time.After(5 * time.Second)
	for len(got) < n {
		select {
		case e := <-events:
			got = append(got, e)
		case <-deadline:
			t.Fatalf("received %d of %d events: %+v", len(got), n, got)
		}
	}
	return got
}

func TestRecoverClosesFactsLeftOpenByAPreviousProcess(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	_, item, err := store.AdmitPrompt(ctx, session.ID, "", "hello", protocol.InboxDeliveryQueue, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	messageID := protocol.NewID(protocol.PrefixMessage)
	started, err := store.AppendBatch(ctx, session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: "x"}),
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID, Step: 1}),
	)
	if err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}

	subscription := store.SubscribeAll()
	defer subscription.Close()
	reconciled, err := agent.Recover(ctx, store, nil)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if !reconciled {
		t.Error("Recover reported nothing to reconcile, want true for open facts")
	}

	events := collect(t, subscription.Events(), 3)
	wantTypes := []string{
		protocol.EventMessageCompleted,
		protocol.EventInboxReset,
		protocol.EventExecutionInterrupted,
	}
	for i, want := range wantTypes {
		if events[i].Type != want {
			t.Errorf("event %d = %s, want %s", i, events[i].Type, want)
		}
	}

	// The execution is closed as interrupted/server_restarted, exactly once.
	latest, err := store.LatestExecution(ctx, session.ID)
	if err != nil {
		t.Fatalf("LatestExecution: %v", err)
	}
	if latest.ID != started[0].ID || latest.Status != protocol.ExecutionStatusInterrupted ||
		latest.Reason != protocol.InterruptReasonServerRestarted {
		t.Errorf("execution = %+v, want %s interrupted by server_restarted", *latest, started[0].ID)
	}
	inbox, err := store.ListInbox(ctx, session.ID)
	if err != nil || len(inbox) != 1 || inbox[0].State != protocol.InboxStatePending {
		t.Errorf("inbox = %+v, %v; want the item back as pending", inbox, err)
	}
	messages, err := store.ListMessages(ctx, session.ID)
	if err != nil || len(messages) != 2 || messages[1].Status != protocol.MessageStatusComplete {
		t.Errorf("messages = %+v, %v; want the open assistant message closed", messages, err)
	}
	stored, err := store.GetSession(ctx, session.ID)
	if err != nil || stored.Status != state.StatusIdle {
		t.Errorf("session = %+v, %v; want idle after recovery", stored, err)
	}

	// Recovery never auto-dispatches: without a wake, nothing runs.
	models := fake.New()
	runtime := agent.New(store, agent.Options{Provider: models})
	runtime.Start(ctx)
	defer func() { _ = runtime.Shutdown(ctx) }()
	time.Sleep(100 * time.Millisecond)
	if models.Calls() != 0 {
		t.Errorf("provider calls after recovery = %d, want 0 without a wake", models.Calls())
	}
}
