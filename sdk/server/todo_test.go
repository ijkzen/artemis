package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/todo"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// todoToolStep scripts a model that replaces the todo list.
func todoToolStep(items []map[string]any) fake.Step {
	input, _ := json.Marshal(map[string]any{"todos": items})
	return fake.Step{
		Deltas: []string{"Planning the work."},
		ToolCalls: []provider.ToolCall{{
			ID:    "provider_todo_1",
			Name:  "todo",
			Input: string(input),
		}},
	}
}

func TestTodoUpdateIsProjectedAndRemindedWithoutBeingPersisted(t *testing.T) {
	t.Parallel()

	// Thirty long items force the reminder over its item and byte caps.
	var items []map[string]any
	for i := 0; i < 30; i++ {
		status := "pending"
		switch i {
		case 0:
			status = "in_progress"
		case 1:
			status = "completed"
		case 2:
			status = "cancelled"
		}
		items = append(items, map[string]any{
			"content": fmt.Sprintf("item %d %s", i, strings.Repeat("detail ", 12)),
			"status":  status,
		})
	}
	model := fake.New(
		todoToolStep(items),
		fake.Step{Deltas: []string{"Plan recorded."}},
		fake.Step{Deltas: []string{"Continuing."}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{SuppressMemoryExtraction: true, Provider: model})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Todo test"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "plan the work"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	updated := decodeEvent(t, waitEvent(t, events, protocol.EventTodoUpdated)).(*protocol.TodoUpdatedData)
	if len(updated.Todos) != len(items) {
		t.Fatalf("event todos = %d, want %d", len(updated.Todos), len(items))
	}
	for i, item := range updated.Todos {
		if !protocol.ValidID(item.ID) || !strings.HasPrefix(item.ID, protocol.PrefixTodo) {
			t.Fatalf("item %d ID = %q", i, item.ID)
		}
	}
	if updated.Todos[2].Status != string(todo.Cancelled) {
		t.Errorf("third item = %+v, want cancelled", updated.Todos[2])
	}

	success := decodeEvent(t, waitEvent(t, events, protocol.EventToolSuccess)).(*protocol.ToolSuccessData)
	if content := contentText(success.Content); !strings.Contains(content, "Updated the todo list: 30 items") {
		t.Errorf("tool result = %q", content)
	}
	waitEvent(t, events, protocol.EventExecutionSucceeded)

	sync, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if len(sync.Todos) != len(items) {
		t.Fatalf("sync todos = %d, want %d", len(sync.Todos), len(items))
	}
	for i, item := range sync.Todos {
		if string(item.ID) != updated.Todos[i].ID || item.Content != updated.Todos[i].Content ||
			string(item.Status) != updated.Todos[i].Status {
			t.Errorf("sync todo %d = %+v, want %+v", i, item, updated.Todos[i])
		}
	}

	// A second turn sends a fresh reminder at the tail of the request.
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "continue"}); err != nil {
		t.Fatalf("second Prompt: %v", err)
	}
	waitEvent(t, events, protocol.EventExecutionSucceeded)

	requests := model.Requests()
	if len(requests) != 3 {
		t.Fatalf("provider requests = %d, want 3", len(requests))
	}
	last := requests[len(requests)-1]
	if len(last.Messages) == 0 {
		t.Fatal("last request has no messages")
	}
	reminder := last.Messages[len(last.Messages)-1]
	if reminder.Role != provider.RoleUser || !strings.Contains(reminder.Text, "<todo-reminder>") {
		t.Fatalf("tail message = %+v, want the todo reminder", reminder)
	}
	if len(reminder.Text) > todo.ReminderMaxBytes {
		t.Errorf("reminder is %d bytes, want at most %d", len(reminder.Text), todo.ReminderMaxBytes)
	}
	if !strings.Contains(reminder.Text, "more items") {
		t.Errorf("reminder was not capped: %q", reminder.Text)
	}
	if !strings.Contains(reminder.Text, "[cancelled]") {
		t.Errorf("reminder hides the cancelled item: %q", reminder.Text)
	}
	for i, message := range last.Messages {
		if i != len(last.Messages)-1 && strings.Contains(message.Text, "<todo-reminder>") {
			t.Errorf("reminder appears at message %d, not only the tail", i)
		}
	}

	// The reminder and the todo event never enter an assistant message: only
	// the tool result and the durable projection carry the list.
	for envelope, err := range client.SessionLog(ctx, session.ID, 0, false) {
		if err != nil {
			t.Fatalf("SessionLog: %v", err)
		}
		switch envelope.Type {
		case protocol.EventMessageCompleted:
			if strings.Contains(string(envelope.Data), "<todo-reminder>") {
				t.Errorf("assistant message persisted the reminder: %s", envelope.Data)
			}
		case protocol.EventTodoUpdated:
			// Expected: the durable projection event.
		default:
			if strings.Contains(string(envelope.Data), "<todo-reminder>") {
				t.Errorf("%s persisted the reminder", envelope.Type)
			}
		}
	}
}

func TestTodoInvalidToolInputIsFedBack(t *testing.T) {
	t.Parallel()

	model := fake.New(
		fake.Step{
			Deltas: []string{"Trying."},
			ToolCalls: []provider.ToolCall{{
				ID: "provider_todo_bad", Name: "todo", Input: `{"todos":[{"content":"","status":"pending"}]}`,
			}},
		},
		fake.Step{Deltas: []string{"I fixed the list."}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Todo test"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "plan"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	failed := decodeEvent(t, waitEvent(t, events, protocol.EventToolFailed)).(*protocol.ToolFailedData)
	if failed.Error.Type != "invalid_tool_input" {
		t.Errorf("failure = %+v", failed)
	}
	waitEvent(t, events, protocol.EventExecutionSucceeded)

	sync, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if len(sync.Todos) != 0 {
		t.Errorf("invalid input changed the todo list: %+v", sync.Todos)
	}
}
