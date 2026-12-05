package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/todo"
	"github.com/ijkzen/artemis/protocol"
)

// Todo and its input limits.
const (
	// maxTodoItems bounds one update's list.
	maxTodoItems = 50
	// maxTodoContentRunes bounds one item's text.
	maxTodoContentRunes = 500
	// maxTodoPayloadBytes bounds the whole todo payload.
	maxTodoPayloadBytes = 32 << 10
)

// TodoStore owns the session's durable todo list. *state.Store satisfies it.
type TodoStore interface {
	ReplaceTodos(ctx context.Context, sessionID string, inputs []todo.Input) ([]todo.Item, bool, error)
}

// Todo is the todo tool: it replaces the session's one ordered list.
type Todo struct{}

// Name implements Tool.
func (*Todo) Name() string { return "todo" }

// Description implements Tool.
func (*Todo) Description() string {
	return "Update the session todo list. Send the full ordered list every time; " +
		"it replaces the previous one. Use it for multi-step work so the user can " +
		"see progress. Statuses: pending, in_progress, completed, cancelled. Keep " +
		"one item in_progress while working, and mark an abandoned item cancelled " +
		"instead of dropping it: cancelled items stay visible. Send an empty list " +
		"to clear it."
}

// InputSchema implements Tool.
func (*Todo) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "todos": {
      "type": "array",
      "maxItems": 50,
      "description": "The full ordered list; it replaces the previous one. Empty clears the list.",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "properties": {
          "content": {"type": "string", "minLength": 1, "maxLength": 500, "description": "The task, described concisely."},
          "status":  {"type": "string", "enum": ["pending", "in_progress", "completed", "cancelled"], "description": "The item's current state."}
        },
        "required": ["content", "status"]
      }
    }
  },
  "required": ["todos"]
}`)
}

type todoPayload struct {
	Todos []todoItemPayload `json:"todos"`
}

type todoItemPayload struct {
	Content string `json:"content"`
	Status  string `json:"status"`
}

// parseTodoInput decodes the strict input shape and enforces the todo limits.
func parseTodoInput(input json.RawMessage) ([]todo.Input, *Error) {
	if len(input) == 0 {
		return nil, invalidInput("todo", "input must be a JSON object")
	}
	if len(input) > maxTodoPayloadBytes {
		return nil, &Error{Type: "content_too_large", Message: "The todo payload is larger than 32 KiB."}
	}
	var payload todoPayload
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return nil, invalidInput("todo", "%v", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, invalidInput("todo", "unexpected trailing data")
	}
	if payload.Todos == nil {
		return nil, invalidInput("todo", "todos is required; send an empty list to clear it")
	}
	if len(payload.Todos) > maxTodoItems {
		return nil, invalidInput("todo", "at most %d items are allowed", maxTodoItems)
	}

	inputs := make([]todo.Input, len(payload.Todos))
	for i, item := range payload.Todos {
		status := todo.Status(item.Status)
		switch {
		case strings.TrimSpace(item.Content) == "":
			return nil, invalidInput("todo", "item %d content is required", i+1)
		case utf8.RuneCountInString(item.Content) > maxTodoContentRunes:
			return nil, invalidInput("todo", "item %d content is longer than %d characters", i+1, maxTodoContentRunes)
		case !status.Valid():
			return nil, invalidInput("todo", "item %d has unknown status %q", i+1, item.Status)
		}
		inputs[i] = todo.Input{Content: item.Content, Status: status}
	}
	return inputs, nil
}

// Prepare implements Tool. The todo list is a session resource, so the call
// checks the todo permission before the store is touched.
func (*Todo) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	inputs, inputErr := parseTodoInput(input)
	if inputErr != nil {
		return nil, inputErr
	}
	return &Plan{
		Checks: []permission.Check{{Action: permission.ActionTodo, Resource: "*"}},
		Run: func(ctx context.Context) (*Result, error) {
			if env == nil || env.Todos == nil {
				return nil, &Error{Type: "internal_error", Message: "The todo tool has no session store."}
			}
			items, changed, err := env.Todos.ReplaceTodos(ctx, env.SessionID, inputs)
			if err != nil {
				return nil, err
			}
			return todoResult(items, changed), nil
		},
	}, nil
}

// todoMetadata is the structured result of a todo update.
type todoMetadata struct {
	Count      int  `json:"count"`
	Pending    int  `json:"pending"`
	InProgress int  `json:"inProgress"`
	Completed  int  `json:"completed"`
	Cancelled  int  `json:"cancelled"`
	Changed    bool `json:"changed"`
}

// todoResult reports the projection the call produced.
func todoResult(items []todo.Item, changed bool) *Result {
	counts := todo.Count(items)
	metadata := todoMetadata{
		Count:      counts.Total(),
		Pending:    counts.Pending,
		InProgress: counts.InProgress,
		Completed:  counts.Completed,
		Cancelled:  counts.Cancelled,
		Changed:    changed,
	}
	text := todoText(metadata)
	raw, err := json.Marshal(metadata)
	if err != nil {
		// The metadata is a plain struct of numbers; encoding cannot fail.
		panic("tool: encode todo metadata: " + err.Error())
	}
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: text}},
		Metadata: raw,
	}
}

func todoText(metadata todoMetadata) string {
	if metadata.Count == 0 {
		return "Cleared the todo list."
	}
	counts := todo.Counts{
		Pending:    metadata.Pending,
		InProgress: metadata.InProgress,
		Completed:  metadata.Completed,
		Cancelled:  metadata.Cancelled,
	}
	verb := "Updated the todo list"
	if !metadata.Changed {
		verb = "The todo list is unchanged"
	}
	return fmt.Sprintf("%s: %s (%s).", verb, todo.CountText(metadata.Count), counts.Summary())
}
