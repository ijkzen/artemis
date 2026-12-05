package state_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/todo"
	"github.com/ijkzen/artemis/protocol"
)

func replaceTodos(t *testing.T, store *state.Store, sessionID string, inputs ...todo.Input) ([]todo.Item, bool) {
	t.Helper()
	items, changed, err := store.ReplaceTodos(context.Background(), sessionID, inputs)
	if err != nil {
		t.Fatalf("ReplaceTodos: %v", err)
	}
	return items, changed
}

func TestReplaceTodosPersistsOrderAndIdentity(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	items, changed := replaceTodos(t, store, session.ID,
		todo.Input{Content: "first", Status: todo.Pending},
		todo.Input{Content: "second", Status: todo.InProgress},
		todo.Input{Content: "third", Status: todo.Completed},
	)
	if !changed {
		t.Fatal("first ReplaceTodos reported unchanged")
	}
	if len(items) != 3 {
		t.Fatalf("items = %+v", items)
	}
	for i, item := range items {
		if !protocol.ValidID(item.ID) || !strings.HasPrefix(item.ID, protocol.PrefixTodo) {
			t.Errorf("item %d ID = %q, want a todo_ prefixed UUIDv7", i, item.ID)
		}
	}
	if items[0].Content != "first" || items[1].Status != todo.InProgress {
		t.Errorf("items = %+v", items)
	}
	firstIDs := []string{items[0].ID, items[1].ID, items[2].ID}

	// A status change keeps each item's identity.
	items, changed = replaceTodos(t, store, session.ID,
		todo.Input{Content: "first", Status: todo.Completed},
		todo.Input{Content: "second", Status: todo.InProgress},
		todo.Input{Content: "third", Status: todo.Cancelled},
	)
	if !changed {
		t.Fatal("status update reported unchanged")
	}
	for i := range firstIDs {
		if items[i].ID != firstIDs[i] {
			t.Errorf("item %d ID = %q, want stable %q", i, items[i].ID, firstIDs[i])
		}
	}

	// Re-sending the same list writes nothing.
	stored, err := store.ListTodos(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListTodos: %v", err)
	}
	before := len(readLog(t, store, session.ID, 0))
	if _, changed := replaceTodos(t, store, session.ID,
		todo.Input{Content: "first", Status: todo.Completed},
		todo.Input{Content: "second", Status: todo.InProgress},
		todo.Input{Content: "third", Status: todo.Cancelled},
	); changed {
		t.Fatal("identical list reported changed")
	}
	if after := len(readLog(t, store, session.ID, 0)); after != before {
		t.Errorf("identical list appended %d events", after-before)
	}
	if !reflect.DeepEqual(stored, items) {
		t.Errorf("ListTodos = %+v, ReplaceTodos = %+v", stored, items)
	}

	// New content gets a new ID; removed content leaves the projection.
	items, changed = replaceTodos(t, store, session.ID,
		todo.Input{Content: "first", Status: todo.Completed},
		todo.Input{Content: "new second", Status: todo.Pending},
	)
	if !changed {
		t.Fatal("content change reported unchanged")
	}
	if items[0].ID != firstIDs[0] {
		t.Errorf("unchanged content ID = %q, want %q", items[0].ID, firstIDs[0])
	}
	if items[1].ID == firstIDs[1] {
		t.Error("changed content reused the old item's ID")
	}

	// An empty list clears the projection.
	items, changed = replaceTodos(t, store, session.ID)
	if !changed || len(items) != 0 {
		t.Fatalf("clear = %+v, changed=%v", items, changed)
	}
	stored, err = store.ListTodos(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListTodos: %v", err)
	}
	if len(stored) != 0 {
		t.Errorf("ListTodos after clear = %+v", stored)
	}
}

func TestTodoUpdateIsDurableAndIncludedInSessionState(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	items, _ := replaceTodos(t, store, session.ID,
		todo.Input{Content: "one", Status: todo.Pending},
		todo.Input{Content: "two", Status: todo.Cancelled},
	)

	events := readLog(t, store, session.ID, 0)
	var updated *protocol.TodoUpdatedData
	for _, event := range events {
		if event.Type != protocol.EventTodoUpdated {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode session.todo.updated: %v", err)
		}
		updated = data.(*protocol.TodoUpdatedData)
	}
	if updated == nil {
		t.Fatal("no session.todo.updated event was appended")
	}
	if len(updated.Todos) != 2 ||
		updated.Todos[0].ID != items[0].ID || updated.Todos[0].Status != string(todo.Pending) ||
		updated.Todos[1].Status != string(todo.Cancelled) {
		t.Errorf("event payload = %+v, want the full ordered list", updated.Todos)
	}

	current, err := store.SessionState(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("SessionState: %v", err)
	}
	if !reflect.DeepEqual(current.Todos, items) {
		t.Errorf("SessionState.Todos = %+v, want %+v", current.Todos, items)
	}
}

func TestTodosSurviveReopen(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	items, _ := replaceTodos(t, store, session.ID,
		todo.Input{Content: "keep me", Status: todo.Pending},
		todo.Input{Content: "and me", Status: todo.Cancelled},
	)
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	stored, err := reopened.ListTodos(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListTodos: %v", err)
	}
	if !reflect.DeepEqual(stored, items) {
		t.Errorf("todos after reopen = %+v, want %+v", stored, items)
	}
}

func TestReplaceTodosUnknownSessionIsNotFound(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	_, _, err := store.ReplaceTodos(context.Background(),
		protocol.NewID(protocol.PrefixSession),
		[]todo.Input{{Content: "one", Status: todo.Pending}})
	if !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("ReplaceTodos = %v, want ErrNotFound", err)
	}
}
