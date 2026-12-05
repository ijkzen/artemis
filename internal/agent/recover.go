package agent

import (
	"context"
	"errors"
	"log/slog"
	"sort"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Recover reconciles facts left open by a previous process before the server
// starts serving requests. It reports whether it reconciled anything, so the
// API can announce server.restarted on the next global feed attach.
//
// Open executions are closed as interrupted/server_restarted, assistant
// messages that were still streaming are completed with the text that was
// durably known (empty, because token deltas are never stored), and delivering
// inbox items return to pending. Nothing is auto-dispatched: work resumes only
// on a new wake.
func Recover(ctx context.Context, store *state.Store, logger *slog.Logger) (bool, error) {
	if logger == nil {
		logger = slog.Default()
	}

	open, err := store.OpenExecutions(ctx)
	if err != nil {
		return false, err
	}
	delivering, err := store.DeliveringItems(ctx)
	if err != nil {
		return false, err
	}
	streaming, err := store.StreamingMessages(ctx)
	if err != nil {
		return false, err
	}
	if len(open) == 0 && len(delivering) == 0 && len(streaming) == 0 {
		return false, nil
	}

	type facts struct {
		executions []state.Execution
		items      []state.InboxItem
		messages   []state.Message
	}
	bySession := map[string]*facts{}
	of := func(sessionID string) *facts {
		f := bySession[sessionID]
		if f == nil {
			f = &facts{}
			bySession[sessionID] = f
		}
		return f
	}
	for _, execution := range open {
		f := of(execution.SessionID)
		f.executions = append(f.executions, execution)
	}
	for _, item := range delivering {
		f := of(item.SessionID)
		f.items = append(f.items, item)
	}
	for _, message := range streaming {
		f := of(message.SessionID)
		f.messages = append(f.messages, message)
	}

	sessions := make([]string, 0, len(bySession))
	for sessionID := range bySession {
		sessions = append(sessions, sessionID)
	}
	sort.Strings(sessions)

	for _, sessionID := range sessions {
		f := bySession[sessionID]
		openCalls, err := store.OpenToolCalls(ctx, sessionID)
		if err != nil {
			return false, err
		}
		inputs := make([]state.EventInput, 0, len(f.messages)+len(openCalls)+len(f.items)+len(f.executions))
		for _, message := range f.messages {
			inputs = append(inputs, eventInput(protocol.EventMessageCompleted, &protocol.MessageCompletedData{
				MessageID: message.ID,
				Text:      message.Text,
			}))
		}
		for _, call := range openCalls {
			// A call that was running when the process died has no terminal
			// fact. It is closed as failed rather than left open; nothing is
			// ever auto-approved after a restart.
			inputs = append(inputs, eventInput(protocol.EventToolFailed, &protocol.ToolFailedData{
				ToolCallID: call.ToolCallID,
				Tool:       call.Tool,
				Error: protocol.ToolErrorData{
					Type:    "server_restarted",
					Message: "The server restarted before the tool call finished.",
				},
				Content: []protocol.ToolContentPart{{Type: "text",
					Text: "The server restarted before the tool call finished."}},
			}))
		}
		for _, item := range f.items {
			inputs = append(inputs, eventInput(protocol.EventInboxReset, &protocol.InboxResetData{ItemID: item.ID}))
		}
		for range f.executions {
			inputs = append(inputs, eventInput(protocol.EventExecutionInterrupted, &protocol.ExecutionInterruptedData{
				Reason: protocol.InterruptReasonServerRestarted,
			}))
		}
		if _, err := store.AppendBatch(ctx, sessionID, inputs...); err != nil {
			if errors.Is(err, state.ErrNotFound) {
				// The session was deleted between the read and the write.
				continue
			}
			return false, err
		}
		logger.Warn("agent: reconciled work left open by the previous process",
			"session", sessionID,
			"executions", len(f.executions),
			"inbox_items", len(f.items),
			"streaming_messages", len(f.messages),
			"open_tool_calls", len(openCalls),
		)
	}

	return true, nil
}
