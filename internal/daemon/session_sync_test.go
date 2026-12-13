package daemon_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// syncEnv is a handler over a bare store, for the sync read's shape tests.
type syncEnv struct {
	store   *state.Store
	handler *daemon.Handler
	session *state.Session
}

func newSyncEnv(t *testing.T) *syncEnv {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return &syncEnv{store: store, handler: daemon.NewHandler(store, protocol.Meta{}, nil, nil, nil, false), session: session}
}

func (e *syncEnv) append(t *testing.T, data protocol.EventData) {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("encode %T: %v", data, err)
	}
	if _, err := e.store.AppendBatch(context.Background(), e.session.ID,
		state.EventInput{Type: eventTypeOf(data), Version: protocol.EventVersion1, Data: raw},
	); err != nil {
		t.Fatalf("append %T: %v", data, err)
	}
}

// eventTypeOf names the event a payload belongs to. The sync tests append
// exactly the shapes below; a new one fails here rather than silently
// annotating the wrong event.
func eventTypeOf(data protocol.EventData) string {
	switch data.(type) {
	case *protocol.MessageStartedData:
		return protocol.EventMessageStarted
	case *protocol.MessageCompletedData:
		return protocol.EventMessageCompleted
	case *protocol.ToolCalledData:
		return protocol.EventToolCalled
	case *protocol.ToolSuccessData:
		return protocol.EventToolSuccess
	case *protocol.ToolFailedData:
		return protocol.EventToolFailed
	}
	return ""
}

// The sync read carries the conversation's tool calls and reasoning on the
// assistant message they belong to, so a client's transcript renders them
// without a log replay.
func TestSessionSyncCarriesReasoningAndToolCalls(t *testing.T) {
	env := newSyncEnv(t)
	messageID := protocol.NewID(protocol.PrefixMessage)
	callID := protocol.NewID(protocol.PrefixToolCall)
	env.append(t, &protocol.MessageStartedData{MessageID: messageID, Step: 1})
	env.append(t, &protocol.ToolCalledData{
		ToolCallID: callID, Tool: "read", Title: "Read tracked.txt",
		Input: json.RawMessage(`{"path":"tracked.txt"}`), MessageID: messageID,
	})
	env.append(t, &protocol.ToolSuccessData{
		ToolCallID: callID, Tool: "read",
		Content:    []protocol.ToolContentPart{{Type: "text", Text: "original"}},
		DurationMs: 12,
	})
	env.append(t, &protocol.MessageCompletedData{
		MessageID: messageID,
		Text:      "done",
		Reasoning: []protocol.MessageReasoningData{{Text: "why", DurationMs: 4200}},
	})

	sync, err := env.handler.GetSessionSync(context.Background(),
		protocol.GetSessionSyncParams{ID: protocol.ID(env.session.ID)})
	if err != nil {
		t.Fatalf("GetSessionSync: %v", err)
	}
	var message *protocol.Message
	for i := range sync.Messages {
		if sync.Messages[i].ID == protocol.ID(messageID) {
			message = &sync.Messages[i]
		}
	}
	if message == nil {
		t.Fatalf("the sync read lost the assistant message: %+v", sync.Messages)
	}
	if len(message.Reasoning) != 1 || message.Reasoning[0].Text != "why" {
		t.Errorf("reasoning = %+v, want the reasoning text", message.Reasoning)
	}
	if got := message.Reasoning[0].DurationMs.Or(0); got != 4200 {
		t.Errorf("reasoning duration = %d, want the recorded 4200 ms", got)
	}
	if len(message.ToolCalls) != 1 {
		t.Fatalf("toolCalls = %+v, want the one call", message.ToolCalls)
	}
	call := message.ToolCalls[0]
	if call.ToolCallID != string(callID) || call.Tool != "read" {
		t.Errorf("call identity = %+v, want read/%s", call, callID)
	}
	if !call.Title.Set || call.Title.Value != "Read tracked.txt" {
		t.Errorf("call title = %+v, want Read tracked.txt", call.Title)
	}
	if call.Status != protocol.ToolCallStatusSuccess {
		t.Errorf("call status = %q, want success", call.Status)
	}
	if !call.Input.Set {
		t.Errorf("call input is not set: %+v", call)
	}
	if len(call.Content) != 1 || !call.Content[0].Text.Set || call.Content[0].Text.Value != "original" {
		t.Errorf("call content = %+v, want the text part", call.Content)
	}
	if !call.DurationMs.Set || call.DurationMs.Value != 12 {
		t.Errorf("call duration = %+v, want 12", call.DurationMs)
	}
	if call.Error.Set {
		t.Errorf("a successful call carries an error: %+v", call.Error)
	}
}

// A call whose terminal fact is a failure carries the failure, and a call
// the log has not closed yet reads as running.
func TestSessionSyncCarriesFailedAndRunningCalls(t *testing.T) {
	env := newSyncEnv(t)
	messageID := protocol.NewID(protocol.PrefixMessage)
	failedID := protocol.NewID(protocol.PrefixToolCall)
	openID := protocol.NewID(protocol.PrefixToolCall)
	env.append(t, &protocol.MessageStartedData{MessageID: messageID, Step: 1})
	env.append(t, &protocol.ToolCalledData{
		ToolCallID: failedID, Tool: "shell",
		Input: json.RawMessage(`{"command":"false"}`), MessageID: messageID,
	})
	env.append(t, &protocol.ToolCalledData{
		ToolCallID: openID, Tool: "read",
		Input: json.RawMessage(`{"path":"tracked.txt"}`), MessageID: messageID,
	})
	env.append(t, &protocol.ToolFailedData{
		ToolCallID: failedID, Tool: "shell",
		Error:      protocol.ToolErrorData{Type: "exit", Message: "exited with code 1"},
		DurationMs: 5,
	})

	sync, err := env.handler.GetSessionSync(context.Background(),
		protocol.GetSessionSyncParams{ID: protocol.ID(env.session.ID)})
	if err != nil {
		t.Fatalf("GetSessionSync: %v", err)
	}
	var message *protocol.Message
	for i := range sync.Messages {
		if sync.Messages[i].ID == protocol.ID(messageID) {
			message = &sync.Messages[i]
		}
	}
	if message == nil {
		t.Fatalf("the sync read lost the assistant message: %+v", sync.Messages)
	}
	if len(message.ToolCalls) != 2 {
		t.Fatalf("toolCalls = %+v, want both calls", message.ToolCalls)
	}
	if message.ToolCalls[0].Status != protocol.ToolCallStatusFailed ||
		!message.ToolCalls[0].Error.Set || message.ToolCalls[0].Error.Value.Message != "exited with code 1" {
		t.Errorf("failed call = %+v, want the typed failure", message.ToolCalls[0])
	}
	if message.ToolCalls[1].Status != protocol.ToolCallStatusRunning {
		t.Errorf("open call = %+v, want running", message.ToolCalls[1])
	}
}
