package todo_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/todo"
)

func TestReminderEmpty(t *testing.T) {
	t.Parallel()

	if got := todo.Reminder(nil); got != "" {
		t.Fatalf("Reminder(nil) = %q, want empty", got)
	}
}

func TestReminderRendersOrderedStatesAndCounts(t *testing.T) {
	t.Parallel()

	items := []todo.Item{
		{ID: "todo_1", Content: "Implement the todos", Status: todo.InProgress},
		{ID: "todo_2", Content: "Wire the question sheet", Status: todo.Pending},
		{ID: "todo_3", Content: "Ship it", Status: todo.Completed},
		{ID: "todo_4", Content: "A cancelled idea", Status: todo.Cancelled},
	}
	got := todo.Reminder(items)
	for _, want := range []string{
		"Current todo list: 4 items (1 pending, 1 in progress, 1 completed, 1 cancelled).",
		"1. [in_progress] Implement the todos",
		"2. [pending] Wire the question sheet",
		"3. [completed] Ship it",
		"4. [cancelled] A cancelled idea",
		"</todo-reminder>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("reminder = %q, missing %q", got, want)
		}
	}
}

func TestReminderFlattensAndClampsOneItem(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", todo.ReminderLineRunes+50)
	got := todo.Reminder([]todo.Item{
		{ID: "todo_1", Content: "line one\nline two\t" + long, Status: todo.Pending},
	})
	if strings.Contains(got, "\nline") {
		t.Errorf("reminder kept a raw content newline: %q", got)
	}
	line := strings.Split(got, "\n")[2]
	if !strings.Contains(line, "line one line two") {
		t.Errorf("content was not flattened: %q", line)
	}
	if !strings.Contains(line, "...") {
		t.Errorf("long content was not clamped: %q", line)
	}
}

func TestReminderCapsItemCountAndBytes(t *testing.T) {
	t.Parallel()

	var items []todo.Item
	for i := 0; i < todo.ReminderMaxItems+10; i++ {
		items = append(items, todo.Item{
			ID:      fmt.Sprintf("todo_%d", i),
			Content: fmt.Sprintf("item %d %s", i, strings.Repeat("long ", 200)),
			Status:  todo.Pending,
		})
	}
	got := todo.Reminder(items)
	if len(got) > todo.ReminderMaxBytes {
		t.Fatalf("reminder is %d bytes, want at most %d", len(got), todo.ReminderMaxBytes)
	}
	if !strings.Contains(got, "more items") {
		t.Errorf("reminder did not report omitted items: %q", got)
	}
	if numbered := strings.Count(got, ". ["); numbered > todo.ReminderMaxItems {
		t.Errorf("reminder rendered %d items, want at most %d", numbered, todo.ReminderMaxItems)
	}
}
