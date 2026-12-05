// Package todo defines the session todo list: one ordered list of items, its
// four states, and the bounded reminder the agent appends to each model
// request.
package todo

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Status is one todo item's state.
type Status string

// Todo item states.
const (
	Pending    Status = "pending"
	InProgress Status = "in_progress"
	Completed  Status = "completed"
	Cancelled  Status = "cancelled"
)

// Valid reports whether s is one of the four states.
func (s Status) Valid() bool {
	switch s {
	case Pending, InProgress, Completed, Cancelled:
		return true
	default:
		return false
	}
}

// Label is the human-readable form used in counts and reminders.
func (s Status) Label() string {
	if s == InProgress {
		return "in progress"
	}
	return string(s)
}

// Counts is the number of items in each state.
type Counts struct {
	Pending    int
	InProgress int
	Completed  int
	Cancelled  int
}

// Count counts items by state.
func Count(items []Item) Counts {
	var counts Counts
	for _, item := range items {
		switch item.Status {
		case Pending:
			counts.Pending++
		case InProgress:
			counts.InProgress++
		case Completed:
			counts.Completed++
		case Cancelled:
			counts.Cancelled++
		}
	}
	return counts
}

// Total is the number of counted items.
func (c Counts) Total() int {
	return c.Pending + c.InProgress + c.Completed + c.Cancelled
}

// Summary lists the non-zero states as "N label" entries, in list order.
func (c Counts) Summary() string {
	var parts []string
	for _, entry := range []struct {
		count  int
		status Status
	}{
		{c.Pending, Pending},
		{c.InProgress, InProgress},
		{c.Completed, Completed},
		{c.Cancelled, Cancelled},
	} {
		if entry.count > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", entry.count, entry.status.Label()))
		}
	}
	return strings.Join(parts, ", ")
}

// CountText returns "1 item" or "N items".
func CountText(n int) string {
	if n == 1 {
		return "1 item"
	}
	return fmt.Sprintf("%d items", n)
}

// Item is one stored todo item. The list order is the position.
type Item struct {
	ID      string
	Content string
	Status  Status
}

// Input is one item of a todo tool call. The store assigns its ID.
type Input struct {
	Content string
	Status  Status
}

// Reminder bounds. The reminder rides every model request, so it stays small
// enough not to crowd the conversation it is appended to.
const (
	// ReminderMaxItems is the most items one reminder renders.
	ReminderMaxItems = 20
	// ReminderMaxBytes bounds the reminder's encoded text.
	ReminderMaxBytes = 2048
	// ReminderLineRunes bounds one item line's content.
	ReminderLineRunes = 160
)

const reminderFooter = "Keep this list current with the todo tool; update statuses as work progresses."

// Reminder builds the transient reminder appended to a model request. It
// returns "" for an empty list. The text is capped by ReminderMaxItems and
// ReminderMaxBytes; items beyond either bound are reported as a count.
func Reminder(items []Item) string {
	if len(items) == 0 {
		return ""
	}

	var counts = Count(items)
	var header strings.Builder
	fmt.Fprintf(&header, "<todo-reminder>\nCurrent todo list: %s", CountText(len(items)))
	if summary := counts.Summary(); summary != "" {
		header.WriteString(" (" + summary + ")")
	}
	header.WriteString(".\n")

	// Render item lines until either cap would be exceeded. The footer and the
	// worst-case truncation line are reserved up front, so the final text never
	// grows past the byte bound.
	reserve := len(reminderFooter) + 1 + 64
	budget := ReminderMaxBytes - header.Len() - reserve
	lines := make([]string, 0, min(len(items), ReminderMaxItems))
	used := 0
	for _, item := range items {
		if len(lines) == ReminderMaxItems {
			break
		}
		line := fmt.Sprintf("%d. [%s] %s\n", len(lines)+1, item.Status, oneLine(item.Content, ReminderLineRunes))
		if used+len(line) > budget {
			break
		}
		lines = append(lines, line)
		used += len(line)
	}
	if len(lines) == 0 {
		// Not even one item fits. Still report the counts, which is the useful
		// part, and say how many were omitted.
		lines = append(lines, fmt.Sprintf("(%d items not shown)\n", len(items)))
		used = len(lines[0])
	}

	var out strings.Builder
	out.Grow(len(header.String()) + used + reserve)
	out.WriteString(header.String())
	for _, line := range lines {
		out.WriteString(line)
	}
	if omitted := len(items) - len(lines); omitted > 0 {
		fmt.Fprintf(&out, "... and %d more %s.\n", omitted, plural(omitted))
	}
	out.WriteString(reminderFooter)
	out.WriteString("\n</todo-reminder>")
	return out.String()
}

func plural(n int) string {
	if n == 1 {
		return "item"
	}
	return "items"
}

// oneLine flattens content to one line and clamps it to limit runes.
func oneLine(content string, limit int) string {
	content = strings.Join(strings.Fields(content), " ")
	if utf8.RuneCountInString(content) <= limit {
		return content
	}
	runes := []rune(content)
	return string(runes[:limit]) + "..."
}
