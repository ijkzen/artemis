package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// Invariant: an execution panic is contained, the partial message and every open
// tool call settle exactly once, and the failed turn resets/pauses its inbox and
// releases the durable claim instead of crashing the server process.
func TestExecutionPanicFlushesPartialAndSettlesLedgerExactlyOnce(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	const (
		partialText           = "partial output before the execution panic"
		openCallID            = "call_open_at_execution_panic"
		currentProviderCallID = "provider_call_current_at_execution_panic"
	)
	historicalMessageID := protocol.NewID(protocol.PrefixMessage)
	if _, err := store.AppendBatch(ctx, session.ID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: historicalMessageID}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{MessageID: historicalMessageID, Text: "historical assistant"}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: openCallID, Tool: "read", Input: json.RawMessage(`{"path":"go.mod"}`), MessageID: historicalMessageID,
		}),
	); err != nil {
		t.Fatalf("seed open tool call: %v", err)
	}

	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: func(_ context.Context, index int) (provider.Event, error) {
			switch index {
			case 0:
				return &provider.ToolCalls{Calls: []provider.ToolCall{{
					ID: currentProviderCallID, Name: "blocker", Input: `{}`,
				}}}, nil
			case 1:
				return &provider.TextDelta{Text: partialText}, nil
			default:
				panic("execution panic fixture")
			}
		}}
	}}
	blocker := &planTool{name: "blocker", prepare: func(json.RawMessage) (*tool.Plan, error) {
		return &tool.Plan{Run: func(ctx context.Context) (*tool.Result, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}, nil
	}}
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{blocker}, nil, nil)
	_, admitted, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "trigger the execution panic", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)

	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusFailed || execution.Code != "panic" {
		t.Fatalf("execution = %+v, want one failed execution with code panic", execution)
	}
	waitClaimReleased(t, store, session.ID)
	if _, _, ok := runtime.Streaming(session.ID); ok {
		t.Fatal("streaming entry survived the recovered execution panic")
	}

	messages, err := store.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	partialCount := 0
	for _, message := range messages {
		if message.Text == partialText {
			partialCount++
			if message.Status != protocol.MessageStatusComplete {
				t.Errorf("partial message status = %q, want complete", message.Status)
			}
		}
	}
	if partialCount != 1 {
		t.Errorf("completed partial messages = %d, want exactly one", partialCount)
	}

	exchanges, err := store.ToolExchanges(ctx, session.ID)
	if err != nil {
		t.Fatalf("ToolExchanges: %v", err)
	}
	terminalCount := 0
	currentTerminalCount := 0
	for _, exchange := range exchanges {
		switch {
		case exchange.ToolCallID == openCallID:
			terminalCount++
			if exchange.Status != "error" || exchange.Error == nil || exchange.Error.Type != "internal_error" {
				t.Errorf("open call after panic = %+v, want one internal_error terminal", exchange)
			}
		case exchange.ProviderCallID == currentProviderCallID:
			currentTerminalCount++
			if exchange.Status != "error" || exchange.Error == nil || exchange.Error.Type != "aborted" {
				t.Errorf("current tool call after panic = %+v, want one aborted terminal", exchange)
			}
		}
	}
	if terminalCount != 1 {
		t.Errorf("open call exchanges = %d, want exactly one", terminalCount)
	}
	if currentTerminalCount != 1 {
		t.Errorf("current tool call exchanges = %d, want exactly one", currentTerminalCount)
	}
	if open, err := store.OpenToolCalls(ctx, session.ID); err != nil || len(open) != 0 {
		t.Errorf("OpenToolCalls after panic = %+v, %v; want none", open, err)
	}

	item, err := store.GetInboxItem(ctx, admitted.ID)
	if err != nil {
		t.Fatalf("GetInboxItem: %v", err)
	}
	if item.State != protocol.InboxStatePending {
		t.Errorf("inbox item state = %q, want pending after panic", item.State)
	}
	stored, err := store.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if stored.Status != string(protocol.SessionStatusFailed) || !stored.InboxPaused || stored.InboxPauseReason != protocol.InboxPauseError {
		t.Errorf("session after panic = %+v, want failed with an error-paused inbox", stored)
	}

	events := readAllSessionEvents(t, store, session.ID)
	for _, eventType := range []string{
		protocol.EventExecutionStarted,
		protocol.EventExecutionFailed,
		protocol.EventInboxDelivered,
		protocol.EventInboxReset,
		protocol.EventInboxPaused,
	} {
		if count := countEventType(events, eventType); count != 1 {
			t.Errorf("%s count = %d, want exactly one", eventType, count)
		}
	}
	for _, eventType := range []string{protocol.EventToolCalled, protocol.EventToolFailed} {
		if count := countEventType(events, eventType); count != 2 {
			t.Errorf("%s count = %d, want the historical and current calls", eventType, count)
		}
	}
	for _, eventType := range []string{
		protocol.EventExecutionSucceeded,
		protocol.EventExecutionInterrupted,
		protocol.EventInboxConsumed,
		protocol.EventToolSuccess,
	} {
		if count := countEventType(events, eventType); count != 0 {
			t.Errorf("%s count = %d, want none", eventType, count)
		}
	}
	partialCompletions := 0
	for _, event := range events {
		if event.Type != protocol.EventMessageCompleted {
			continue
		}
		var completed protocol.MessageCompletedData
		if err := json.Unmarshal(event.Data, &completed); err != nil {
			t.Fatalf("decode message.completed: %v", err)
		}
		if completed.Text == partialText {
			partialCompletions++
		}
	}
	if partialCompletions != 1 {
		t.Errorf("partial message.completed events = %d, want exactly one", partialCompletions)
	}
	if _, err := store.ExecutionClaim(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("execution claim after panic = %v, want released", err)
	}
}
