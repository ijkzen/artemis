package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/ijkzen/artemis/internal/todo"
	"github.com/ijkzen/artemis/protocol"
)

// todoProjections registers the todo event shape. A todo update carries the
// full ordered list, so its projection replaces the session's rows.
var todoProjections = map[eventKey]projection{
	{protocol.EventTodoUpdated, protocol.EventVersion1}: {apply: projectTodoUpdated},
}

func init() {
	for key, p := range todoProjections {
		projections[key] = p
	}
}

func projectTodoUpdated(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	updated := data.(*protocol.TodoUpdatedData)
	if _, err := tx.ExecContext(ctx, `DELETE FROM todos WHERE session_id = ?`, e.SessionID); err != nil {
		return fmt.Errorf("clear todos: %w", err)
	}
	for position, item := range updated.Todos {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO todos (id, session_id, position, content, status, updated_ms)
			VALUES (?, ?, ?, ?, ?, ?)`,
			item.ID, e.SessionID, position, item.Content, item.Status, e.CreatedMs,
		); err != nil {
			return fmt.Errorf("insert todo: %w", err)
		}
	}
	return nil
}

// ReplaceTodos stores the session's full ordered todo list and returns the
// projection. The event is appended only when the list changed. An item keeps
// its ID while its content is unchanged, so a status update is not a new item
// and a UI key stays stable. An empty inputs slice clears the list.
func (s *Store) ReplaceTodos(ctx context.Context, sessionID string, inputs []todo.Input) ([]todo.Item, bool, error) {
	var items []todo.Item
	changed := false
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := s.readSession(ctx, w.tx, sessionID); err != nil {
			return err
		}
		existing, err := listTodos(ctx, w.tx, sessionID)
		if err != nil {
			return err
		}
		next := assignTodoIDs(existing, inputs)
		if sameTodos(existing, next) {
			items = existing
			return nil
		}

		data, err := json.Marshal(protocol.TodoUpdatedData{Todos: todoData(next)})
		if err != nil {
			return fmt.Errorf("state: encode session.todo.updated: %w", err)
		}
		if _, err := w.append(ctx, sessionID, protocol.EventTodoUpdated, protocol.EventVersion1, data,
			projections[eventKey{protocol.EventTodoUpdated, protocol.EventVersion1}]); err != nil {
			return err
		}
		items, changed = next, true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return items, changed, nil
}

// ListTodos returns the session's ordered todo list. A session with no list
// returns an empty slice.
func (s *Store) ListTodos(ctx context.Context, sessionID string) ([]todo.Item, error) {
	return listTodos(ctx, s.Read, sessionID)
}

// assignTodoIDs matches each input to an existing item by content and reuses
// its ID; an unmatched input gets a fresh todo_ ID. Matching consumes each
// existing ID once, so duplicate contents stay distinct.
func assignTodoIDs(existing []todo.Item, inputs []todo.Input) []todo.Item {
	available := make(map[string][]string, len(existing))
	for _, item := range existing {
		available[item.Content] = append(available[item.Content], item.ID)
	}
	items := make([]todo.Item, len(inputs))
	for i, input := range inputs {
		id := ""
		if ids := available[input.Content]; len(ids) > 0 {
			id, available[input.Content] = ids[0], ids[1:]
		}
		if id == "" {
			id = protocol.NewID(protocol.PrefixTodo)
		}
		items[i] = todo.Item{ID: id, Content: input.Content, Status: input.Status}
	}
	return items
}

// sameTodos reports whether two lists are identical in order, identity, text,
// and state.
func sameTodos(a, b []todo.Item) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// todoData converts the domain items to the event payload shape.
func todoData(items []todo.Item) []protocol.TodoItemData {
	out := make([]protocol.TodoItemData, len(items))
	for i, item := range items {
		out[i] = protocol.TodoItemData{ID: item.ID, Content: item.Content, Status: string(item.Status)}
	}
	return out
}

// listTodos reads the ordered list from q. It returns an empty slice for a
// session with no rows.
func listTodos(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, sessionID string) ([]todo.Item, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, content, status FROM todos
		WHERE session_id = ? ORDER BY position`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: list todos: %w", err)
	}
	defer func() { _ = rows.Close() }()

	items := []todo.Item{}
	for rows.Next() {
		var item todo.Item
		if err := rows.Scan(&item.ID, &item.Content, &item.Status); err != nil {
			return nil, fmt.Errorf("state: read todo: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read todos: %w", err)
	}
	return items, nil
}
