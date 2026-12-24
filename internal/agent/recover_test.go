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
func collect(t *testing.T, sub *state.Subscription, n int) []state.Event {
	t.Helper()
	got := make([]state.Event, 0, n)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for len(got) < n {
		e, ok := sub.Recv(ctx)
		if !ok {
			if ctx.Err() != nil {
				t.Fatalf("received %d of %d events: %+v", len(got), n, got)
			}
			t.Fatalf("subscription closed or dropped after %d of %d events: %+v", len(got), n, got)
		}
		got = append(got, e)
	}
	return got
}

func TestRecoverClosesFactsLeftOpenByAPreviousProcess(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	_, item, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "hello", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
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

	events := collect(t, subscription, 3)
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

	// Unclaimed leftover open facts reconcile without auto-dispatch: only a
	// durable execution claim (or a later wake) starts work.
	models := fake.New()
	runtime := agent.New(store, agent.Options{Provider: models})
	runtime.Start(ctx)
	defer func() { _ = runtime.Shutdown(ctx) }()
	time.Sleep(100 * time.Millisecond)
	if models.Calls() != 0 {
		t.Errorf("provider calls after recovery = %d, want 0 without a wake", models.Calls())
	}
}

func TestRecoverFailsToolCallsLeftOpenByAPreviousProcess(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	messageID := protocol.NewID(protocol.PrefixMessage)
	if _, err := store.AppendBatch(ctx, session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID, Step: 1}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: "call_1",
			Tool:       "read",
			Input:      json.RawMessage(`{"path":"a.txt"}`),
			MessageID:  messageID,
		}),
	); err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}

	subscription := store.SubscribeAll()
	defer subscription.Close()
	if _, err := agent.Recover(ctx, store, nil); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	events := collect(t, subscription, 3)
	wantTypes := []string{
		protocol.EventMessageCompleted,
		protocol.EventToolFailed,
		protocol.EventExecutionInterrupted,
	}
	for i, want := range wantTypes {
		if events[i].Type != want {
			t.Errorf("event %d = %s, want %s", i, events[i].Type, want)
		}
	}
	failed, err := protocol.DecodeEventData(events[1].Type, events[1].Version, events[1].Data)
	if err != nil {
		t.Fatalf("decode tool failure: %v", err)
	}
	if typed := failed.(*protocol.ToolFailedData); typed.Error.Type != "server_restarted" {
		t.Errorf("failure = %+v, want server_restarted", typed.Error)
	}

	exchanges, err := store.ToolExchanges(ctx, session.ID)
	if err != nil {
		t.Fatalf("ToolExchanges: %v", err)
	}
	if len(exchanges) != 1 || exchanges[0].Status != "error" || exchanges[0].Error.Type != "server_restarted" {
		t.Errorf("exchanges = %+v, want one server_restarted failure", exchanges)
	}
	open, err := store.OpenToolCalls(ctx, session.ID)
	if err != nil {
		t.Fatalf("OpenToolCalls: %v", err)
	}
	if len(open) != 0 {
		t.Errorf("open calls = %+v, want none", open)
	}
}
