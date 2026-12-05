package tool_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/todo"
	"github.com/ijkzen/artemis/internal/tool"
)

// fakeTodoStore records the inputs it receives and returns a scripted
// projection.
type fakeTodoStore struct {
	sessionID string
	inputs    []todo.Input
	items     []todo.Item
	changed   bool
	err       error
}

func (f *fakeTodoStore) ReplaceTodos(_ context.Context, sessionID string, inputs []todo.Input) ([]todo.Item, bool, error) {
	f.sessionID = sessionID
	f.inputs = append([]todo.Input(nil), inputs...)
	if f.err != nil {
		return nil, false, f.err
	}
	return f.items, f.changed, nil
}

func TestTodoRejectsInvalidInputBeforeAnyCheck(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
	}{
		{name: "missing todos", input: `{}`},
		{name: "unknown field", input: `{"todos":[{"content":"a","status":"pending","extra":1}]}`},
		{name: "too many items", input: fmt.Sprintf(`{"todos":[%s]}`, strings.TrimSuffix(strings.Repeat(`{"content":"a","status":"pending"},`, 51), ","))},
		{name: "empty content", input: `{"todos":[{"content":" ","status":"pending"}]}`},
		{name: "long content", input: `{"todos":[{"content":"` + strings.Repeat("x", 501) + `","status":"pending"}]}`},
		{name: "unknown status", input: `{"todos":[{"content":"a","status":"done"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gate := &fakeGate{}
			store := &fakeTodoStore{}
			runtime := tool.NewRuntime(tool.Options{Gate: gate, Todos: store})
			env, _ := newEnv(t)
			_, failure := runtime.Execute(context.Background(), env, tool.Call{
				ID: "call_1", Name: "todo", Input: json.RawMessage(tc.input),
			})
			if failure == nil || failure.Type != "invalid_tool_input" {
				t.Fatalf("failure = %+v, want invalid_tool_input", failure)
			}
			if len(gate.requests) != 0 || store.inputs != nil {
				t.Errorf("invalid input reached the gate or store")
			}
		})
	}
}

func TestTodoReplacesTheListAndReportsCounts(t *testing.T) {
	t.Parallel()

	store := &fakeTodoStore{
		items: []todo.Item{
			{ID: "todo_1", Content: "first", Status: todo.Pending},
			{ID: "todo_2", Content: "second", Status: todo.InProgress},
			{ID: "todo_3", Content: "third", Status: todo.Cancelled},
		},
		changed: true,
	}
	gate := &fakeGate{}
	runtime := tool.NewRuntime(tool.Options{Gate: gate, Todos: store})
	env, _ := newEnv(t)
	input := `{"todos":[
		{"content":"first","status":"pending"},
		{"content":"second","status":"in_progress"},
		{"content":"third","status":"cancelled"}
	]}`
	result, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "todo", Input: json.RawMessage(input),
	})
	if failure != nil {
		t.Fatalf("Execute: %+v", failure)
	}
	if check := gate.requests[0].Checks[0]; check.Action != permission.ActionTodo || check.Resource != "*" {
		t.Errorf("check = %+v, want todo:*", check)
	}
	if store.sessionID != "ses_1" || len(store.inputs) != 3 || store.inputs[1].Status != todo.InProgress {
		t.Errorf("store inputs = %+v for %q", store.inputs, store.sessionID)
	}
	text := resultText(t, result)
	if !strings.Contains(text, "Updated the todo list: 3 items") ||
		!strings.Contains(text, "1 pending") || !strings.Contains(text, "1 in progress") ||
		!strings.Contains(text, "1 cancelled") {
		t.Errorf("result text = %q", text)
	}
	var metadata struct {
		Count      int  `json:"count"`
		Pending    int  `json:"pending"`
		InProgress int  `json:"inProgress"`
		Cancelled  int  `json:"cancelled"`
		Changed    bool `json:"changed"`
	}
	if err := json.Unmarshal(result.Metadata, &metadata); err != nil {
		t.Fatalf("decode metadata: %v", err)
	}
	if metadata.Count != 3 || metadata.Pending != 1 || metadata.InProgress != 1 ||
		metadata.Cancelled != 1 || !metadata.Changed {
		t.Errorf("metadata = %+v", metadata)
	}
}

func TestTodoEmptyListClearsAndUnchangedIsReported(t *testing.T) {
	t.Parallel()

	clearing := &fakeTodoStore{changed: true}
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Todos: clearing})
	env, _ := newEnv(t)
	result, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "todo", Input: json.RawMessage(`{"todos":[]}`),
	})
	if failure != nil {
		t.Fatalf("clear: %+v", failure)
	}
	if text := resultText(t, result); !strings.Contains(text, "Cleared the todo list.") {
		t.Errorf("clear text = %q", text)
	}

	unchanged := &fakeTodoStore{items: []todo.Item{{ID: "todo_1", Content: "a", Status: todo.Pending}}}
	runtime = tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Todos: unchanged})
	result, failure = runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "todo", Input: json.RawMessage(`{"todos":[{"content":"a","status":"pending"}]}`),
	})
	if failure != nil {
		t.Fatalf("unchanged: %+v", failure)
	}
	if text := resultText(t, result); !strings.Contains(text, "unchanged") {
		t.Errorf("unchanged text = %q", text)
	}
}

func TestTodoWithoutStoreFailsClosed(t *testing.T) {
	t.Parallel()

	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	env, _ := newEnv(t)
	_, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "todo", Input: json.RawMessage(`{"todos":[]}`),
	})
	if failure == nil || failure.Type != "internal_error" {
		t.Fatalf("failure = %+v, want internal_error", failure)
	}
}
