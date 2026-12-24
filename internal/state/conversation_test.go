package state_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// eventInput encodes one durable event for AppendBatch.
func eventInput(t *testing.T, eventType string, data protocol.EventData) state.EventInput {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("encode %s: %v", eventType, err)
	}
	return state.EventInput{Type: eventType, Version: protocol.EventVersion1, Data: raw}
}

// admitPrompt admits a prompt with the default inbox limit.
func admitPrompt(t *testing.T, store *state.Store, sessionID, clientID, text string, delivery protocol.InboxDelivery) (*state.Message, *state.InboxItem) {
	t.Helper()
	message, item, err := store.AdmitPrompt(context.Background(), sessionID,
		state.Prompt{ClientID: clientID, Text: text, Delivery: delivery}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	return message, item
}

func TestAdmitPromptCreatesAUserMessageAndAnInboxItem(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	message, item := admitPrompt(t, store, session.ID, "", "hello", protocol.InboxDeliveryQueue)
	if message.Role != protocol.MessageRoleUser || message.Text != "hello" || message.Status != protocol.MessageStatusComplete {
		t.Errorf("message = %+v, want a complete user message saying hello", *message)
	}
	if !protocol.ValidID(message.ID) || message.ID[:4] != protocol.PrefixMessage {
		t.Errorf("message ID = %q, want a msg_ prefixed UUIDv7", message.ID)
	}
	if item.ID != message.ID || item.MessageID != message.ID || item.Delivery != protocol.InboxDeliveryQueue || item.State != protocol.InboxStatePending {
		t.Errorf("item = %+v, want a pending queue item for %s", *item, message.ID)
	}

	// Admission is durable: the message and inbox item are two events.
	events := readLog(t, store, session.ID, 0)
	if got, want := describedEvents(events), []string{
		"session.created:1", "message.created:2", "inbox.enqueued:3",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("log = %v, want %v", got, want)
	}
	created, err := protocol.DecodeEventData(protocol.EventMessageCreated, protocol.EventVersion1, events[1].Data)
	if err != nil {
		t.Fatalf("decode message.created: %v", err)
	}
	if got := created.(*protocol.MessageCreatedData); got.MessageID != message.ID ||
		got.Role != protocol.MessageRoleUser || got.Text != "hello" {
		t.Errorf("message.created payload = %+v, want the admitted prompt", *got)
	}

	stateNow, err := store.SessionState(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("SessionState: %v", err)
	}
	if stateNow.Watermark != 3 {
		t.Errorf("watermark = %d, want 3", stateNow.Watermark)
	}
	if len(stateNow.Messages) != 1 || stateNow.Messages[0].ID != message.ID {
		t.Errorf("messages = %+v, want the admitted prompt", stateNow.Messages)
	}
	if len(stateNow.Inbox) != 1 || stateNow.Inbox[0].ID != item.ID {
		t.Errorf("inbox = %+v, want the pending item", stateNow.Inbox)
	}
	if stateNow.Execution != nil {
		t.Errorf("execution = %+v, want none yet", stateNow.Execution)
	}
}

func TestAdmitPromptIsIdempotentWithinTheSession(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	elsewhere := createSession(t, store, workspace.ID, "")

	clientID := protocol.NewID(protocol.PrefixMessage)
	firstMessage, firstItem := admitPrompt(t, store, session.ID, clientID, "once", protocol.InboxDeliveryQueue)
	secondMessage, secondItem := admitPrompt(t, store, session.ID, clientID, "once", protocol.InboxDeliveryQueue)
	if firstMessage.ID != clientID || secondMessage.ID != clientID || firstItem.ID != secondItem.ID {
		t.Errorf("repeat admission = %s/%s and %s/%s, want the same stored prompt",
			firstMessage.ID, firstItem.ID, secondMessage.ID, secondItem.ID)
	}
	if got, want := len(readLog(t, store, session.ID, 0)), 3; got != want {
		t.Errorf("log has %d events after a repeated admission, want %d", got, want)
	}

	// The same ID in another session is a different type of reuse.
	_, _, err := store.AdmitPrompt(context.Background(), elsewhere.ID,
		state.Prompt{ClientID: clientID, Text: "elsewhere", Delivery: protocol.InboxDeliveryQueue},
		state.DefaultInboxLimit)
	if !errors.Is(err, state.ErrIDConflict) {
		t.Errorf("cross-session reuse = %v, want ErrIDConflict", err)
	}
	if got := len(readLog(t, store, elsewhere.ID, 0)); got != 1 {
		t.Errorf("conflicting session log has %d events, want only session.created", got)
	}

	// A client-supplied ID of the wrong type is refused before any write.
	_, _, err = store.AdmitPrompt(context.Background(), session.ID,
		state.Prompt{ClientID: protocol.NewID(protocol.PrefixEvent), Text: "wrong type",
			Delivery: protocol.InboxDeliveryQueue},
		state.DefaultInboxLimit)
	if !errors.Is(err, state.ErrIDConflict) {
		t.Errorf("wrong-type ID = %v, want ErrIDConflict", err)
	}
}

func TestAdmitPromptHonoursTheInboxLimit(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	if _, _, err := store.AdmitPrompt(context.Background(), session.ID,
		state.Prompt{Text: "one", Delivery: protocol.InboxDeliveryQueue}, 1); err != nil {
		t.Fatalf("first AdmitPrompt: %v", err)
	}
	_, _, err := store.AdmitPrompt(context.Background(), session.ID,
		state.Prompt{Text: "two", Delivery: protocol.InboxDeliveryQueue}, 1)
	if !errors.Is(err, state.ErrInboxFull) {
		t.Errorf("over-limit admission = %v, want ErrInboxFull", err)
	}
}

func TestExecutionProjectionTracksTheBusyPeriod(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	_, item := admitPrompt(t, store, session.ID, "", "hello", protocol.InboxDeliveryQueue)

	started, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}))
	if err != nil {
		t.Fatalf("append execution.started: %v", err)
	}
	executionID := started[0].ID
	if !protocol.ValidID(executionID) || executionID[:4] != protocol.PrefixEvent {
		t.Errorf("execution ID = %q, want the started event's evt_ ID", executionID)
	}

	busy, err := store.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if busy.Status != state.StatusBusy {
		t.Errorf("status = %q, want busy while an execution is open", busy.Status)
	}

	// At most one execution per session is enforced by the projection.
	if _, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"})); err == nil {
		t.Fatal("a second execution.started succeeded, want a refusal")
	}

	if _, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: executionID}),
		eventInput(t, protocol.EventStepStarted, &protocol.StepStartedData{Step: 1, MessageID: protocol.NewID(protocol.PrefixMessage)}),
		eventInput(t, protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: item.ID}),
	); err != nil {
		t.Fatalf("append delivery and consumption: %v", err)
	}

	if _, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventExecutionSucceeded, &protocol.ExecutionSucceededData{})); err != nil {
		t.Fatalf("append execution.succeeded: %v", err)
	}

	idle, err := store.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession after success: %v", err)
	}
	if idle.Status != state.StatusIdle {
		t.Errorf("status = %q, want idle after the terminal event", idle.Status)
	}
	latest, err := store.LatestExecution(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("LatestExecution: %v", err)
	}
	if latest.ID != executionID || latest.Status != protocol.ExecutionStatusSucceeded || latest.EndedMs == 0 {
		t.Errorf("execution = %+v, want %s succeeded and ended", *latest, executionID)
	}
	// A consumed item leaves the inbox projection.
	if inbox, err := store.ListInbox(context.Background(), session.ID); err != nil || len(inbox) != 0 {
		t.Errorf("inbox = %+v, %v; want empty after consumption", inbox, err)
	}
}

// TestFailedExecutionLeavesTheSessionFailed protects the failed marker: a
// failed execution leaves the session failed — the row's red marker — until
// the next execution opens, while a succeeded one goes back to idle.
func TestFailedExecutionLeavesTheSessionFailed(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "Doomed run")

	if _, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"})); err != nil {
		t.Fatalf("append execution.started: %v", err)
	}
	if _, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventExecutionFailed, &protocol.ExecutionFailedData{Message: "boom"})); err != nil {
		t.Fatalf("append execution.failed: %v", err)
	}

	failed, err := store.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if failed.Status != state.StatusFailed {
		t.Errorf("status = %q, want failed after a failed execution", failed.Status)
	}
	listed, _, err := store.ListSessions(context.Background(), workspace.ID, "", 10)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(listed) != 1 || listed[0].Status != state.StatusFailed {
		t.Fatalf("the listing lost the failed marker: %+v", listed)
	}

	// The next run opens: the marker clears into busy.
	if _, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"})); err != nil {
		t.Fatalf("append the second execution.started: %v", err)
	}
	running, err := store.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession after the second start: %v", err)
	}
	if running.Status != state.StatusBusy {
		t.Errorf("status = %q, want busy once the next execution opens", running.Status)
	}
	if _, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventExecutionSucceeded, &protocol.ExecutionSucceededData{})); err != nil {
		t.Fatalf("append execution.succeeded: %v", err)
	}
	recovered, err := store.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession after success: %v", err)
	}
	if recovered.Status != state.StatusIdle {
		t.Errorf("status = %q, want idle after a succeeded run", recovered.Status)
	}
}

func TestInterruptedExecutionRecordsItsReasonAndResetsTheItem(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	_, item := admitPrompt(t, store, session.ID, "", "hello", protocol.InboxDeliveryQueue)
	started, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: "pending"}))
	if err != nil {
		t.Fatalf("append execution start: %v", err)
	}
	executionID := started[0].ID
	if _, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventInboxReset, &protocol.InboxResetData{ItemID: item.ID}),
		eventInput(t, protocol.EventExecutionInterrupted, &protocol.ExecutionInterruptedData{Reason: protocol.InterruptReasonUser}),
	); err != nil {
		t.Fatalf("append interrupt: %v", err)
	}

	latest, err := store.LatestExecution(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("LatestExecution: %v", err)
	}
	if latest.ID != executionID || latest.Status != protocol.ExecutionStatusInterrupted ||
		latest.Reason != protocol.InterruptReasonUser {
		t.Errorf("execution = %+v, want %s interrupted by user", *latest, executionID)
	}
	inbox, err := store.ListInbox(context.Background(), session.ID)
	if err != nil || len(inbox) != 1 || inbox[0].State != protocol.InboxStatePending {
		t.Errorf("inbox = %+v, %v; want the item reset to pending", inbox, err)
	}
}

func TestMessagesAndUsageAreProjected(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	messageID := protocol.NewID(protocol.PrefixMessage)

	if _, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID, Step: 1}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{
			MessageID: messageID,
			Text:      "done",
			Usage:     &protocol.UsageData{InputTokens: 7, OutputTokens: 2},
			Reasoning: []protocol.MessageReasoningData{{
				Text: "why",
				Meta: &protocol.ProviderMetaData{
					ProviderID: "p", ModelID: "m", Protocol: "anthropic-messages", Signature: "sig",
				},
			}},
		}),
	); err != nil {
		t.Fatalf("append message events: %v", err)
	}

	messages, err := store.ListMessages(context.Background(), session.ID)
	if err != nil || len(messages) != 1 {
		t.Fatalf("ListMessages = %+v, %v; want one message", messages, err)
	}
	message := messages[0]
	if message.ID != messageID || message.Role != protocol.MessageRoleAssistant ||
		message.Text != "done" || message.Status != protocol.MessageStatusComplete || message.Step != 1 {
		t.Errorf("message = %+v, want the completed assistant message", message)
	}
	if message.Usage == nil || message.Usage.InputTokens != 7 || message.Usage.OutputTokens != 2 {
		t.Errorf("usage = %+v, want 7 input and 2 output tokens", message.Usage)
	}
	if len(message.Reasoning) != 1 || message.Reasoning[0].Text != "why" ||
		message.Reasoning[0].Meta == nil || message.Reasoning[0].Meta.Signature != "sig" {
		t.Errorf("reasoning = %+v, want the durable artifact", message.Reasoning)
	}
}

func TestToolExchangeProviderMetadataIsDurable(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	messageID := protocol.NewID(protocol.PrefixMessage)
	callID := protocol.NewID(protocol.PrefixToolCall)
	if _, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID, Step: 1}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: callID, Tool: "read", Input: json.RawMessage(`{"path":"a"}`),
			MessageID: messageID, ProviderCallID: "call_prov",
			ProviderMeta: &protocol.ProviderMetaData{
				ProviderID: "p", ModelID: "m", Protocol: "openai-responses", ItemID: "fc_1",
			},
		}),
	); err != nil {
		t.Fatalf("append tool events: %v", err)
	}
	exchanges, err := store.ToolExchanges(context.Background(), session.ID)
	if err != nil || len(exchanges) != 1 {
		t.Fatalf("ToolExchanges = %+v, %v", exchanges, err)
	}
	if exchanges[0].Meta == nil || exchanges[0].Meta.ItemID != "fc_1" {
		t.Errorf("meta = %+v, want the durable call metadata", exchanges[0].Meta)
	}
}

// The call's display data — the card title, the parsed input, the terminal
// state, the result content, and the duration — survives in the log the
// sync read replays it from.
func TestToolExchangeCarriesDisplayData(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	messageID := protocol.NewID(protocol.PrefixMessage)
	callID := protocol.NewID(protocol.PrefixToolCall)
	if _, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID, Step: 1}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: callID, Tool: "read", Title: "Read tracked.txt",
			Input: json.RawMessage(`{"path":"tracked.txt"}`), MessageID: messageID,
		}),
		eventInput(t, protocol.EventToolSuccess, &protocol.ToolSuccessData{
			ToolCallID: callID, Tool: "read",
			Content: []protocol.ToolContentPart{
				{Type: "text", Text: "original"},
				{Type: "attachment", AttachmentID: "att_0192f3a0-7b1c-7d2e-8f3a-123456789abc", MIME: "text/plain", Name: "out"},
			},
			DurationMs: 12,
		}),
	); err != nil {
		t.Fatalf("append tool events: %v", err)
	}
	exchanges, err := store.ToolExchanges(context.Background(), session.ID)
	if err != nil || len(exchanges) != 1 {
		t.Fatalf("ToolExchanges = %+v, %v", exchanges, err)
	}
	exchange := exchanges[0]
	if exchange.Title != "Read tracked.txt" {
		t.Errorf("title = %q, want Read tracked.txt", exchange.Title)
	}
	if string(exchange.Input) != `{"path":"tracked.txt"}` {
		t.Errorf("input = %s, want the parsed model input", exchange.Input)
	}
	if exchange.Status != "completed" || exchange.Error != nil {
		t.Errorf("status = %q error = %+v, want the success terminal state", exchange.Status, exchange.Error)
	}
	if len(exchange.Content) != 2 || exchange.Content[0].Text != "original" ||
		exchange.Content[1].AttachmentID != "att_0192f3a0-7b1c-7d2e-8f3a-123456789abc" {
		t.Errorf("content = %+v, want the text and attachment parts", exchange.Content)
	}
	if exchange.DurationMs != 12 {
		t.Errorf("durationMs = %d, want 12", exchange.DurationMs)
	}
}

func TestRecoveryQueriesSeeOpenFacts(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	_, item := admitPrompt(t, store, session.ID, "", "hello", protocol.InboxDeliveryQueue)
	messageID := protocol.NewID(protocol.PrefixMessage)
	started, err := store.AppendBatch(context.Background(), session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: "x"}),
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID, Step: 1}),
	)
	if err != nil {
		t.Fatalf("append open facts: %v", err)
	}

	open, err := store.OpenExecutions(context.Background())
	if err != nil || len(open) != 1 || open[0].ID != started[0].ID {
		t.Errorf("OpenExecutions = %+v, %v; want the open execution", open, err)
	}
	delivering, err := store.DeliveringItems(context.Background())
	if err != nil || len(delivering) != 1 || delivering[0].ID != item.ID {
		t.Errorf("DeliveringItems = %+v, %v; want the delivering item", delivering, err)
	}
	streaming, err := store.StreamingMessages(context.Background())
	if err != nil || len(streaming) != 1 || streaming[0].ID != messageID {
		t.Errorf("StreamingMessages = %+v, %v; want the open assistant message", streaming, err)
	}
}

// describedEvents renders durable events as type:seq for order assertions.
func describedEvents(events []state.Event) []string {
	out := make([]string, len(events))
	for i, e := range events {
		out[i] = e.Type + ":" + strconv.FormatInt(e.Seq, 10)
	}
	return out
}
