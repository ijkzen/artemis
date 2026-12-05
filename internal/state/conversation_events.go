package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// conversationProjections registers the conversation event shapes. They are
// merged into the map in event.go at package initialization.
var conversationProjections = map[eventKey]projection{
	{protocol.EventMessageCreated, protocol.EventVersion1}:       {apply: projectMessageCreated},
	{protocol.EventMessageStarted, protocol.EventVersion1}:       {apply: projectMessageStarted},
	{protocol.EventMessageCompleted, protocol.EventVersion1}:     {apply: projectMessageCompleted},
	{protocol.EventInboxEnqueued, protocol.EventVersion1}:        {apply: projectInboxEnqueued},
	{protocol.EventInboxDelivered, protocol.EventVersion1}:       {apply: projectInboxDelivered},
	{protocol.EventInboxConsumed, protocol.EventVersion1}:        {apply: projectInboxConsumed},
	{protocol.EventInboxReset, protocol.EventVersion1}:           {apply: projectInboxReset},
	{protocol.EventExecutionStarted, protocol.EventVersion1}:     {apply: projectExecutionStarted},
	{protocol.EventExecutionSucceeded, protocol.EventVersion1}:   {apply: projectExecutionTerminal},
	{protocol.EventExecutionFailed, protocol.EventVersion1}:      {apply: projectExecutionTerminal},
	{protocol.EventExecutionInterrupted, protocol.EventVersion1}: {apply: projectExecutionTerminal},
	// Step snapshots are projected in snapshot.go; a step without one writes
	// no row.
}

func projectNothing(context.Context, *sql.Tx, *Event) error {
	return nil
}

// nullString stores an optional string as SQL NULL when it is empty.
func nullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func projectMessageCreated(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	created := data.(*protocol.MessageCreatedData)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO messages (id, session_id, role, text, status, step, created_ms, updated_ms)
		VALUES (?, ?, ?, ?, 'complete', 0, ?, ?)`,
		created.MessageID, e.SessionID, created.Role, created.Text, e.CreatedMs, e.CreatedMs)
	if err != nil {
		return fmt.Errorf("insert message: %w", err)
	}
	for i, attachment := range created.Attachments {
		if err := insertAttachmentRef(ctx, tx, attachment.AttachmentID, AttachmentRefMessage,
			created.MessageID, i, e.CreatedMs); err != nil {
			return err
		}
	}
	return nil
}

func projectMessageStarted(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	started := data.(*protocol.MessageStartedData)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO messages (id, session_id, role, text, status, step, created_ms, updated_ms)
		VALUES (?, ?, 'assistant', '', 'streaming', ?, ?, ?)`,
		started.MessageID, e.SessionID, started.Step, e.CreatedMs, e.CreatedMs)
	if err != nil {
		return fmt.Errorf("insert assistant message: %w", err)
	}
	return nil
}

func projectMessageCompleted(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	completed := data.(*protocol.MessageCompletedData)
	var usage protocol.UsageData
	reported := 0
	if completed.Usage != nil {
		usage, reported = *completed.Usage, 1
	}
	reasoning := ""
	if len(completed.Reasoning) > 0 {
		raw, err := json.Marshal(completed.Reasoning)
		if err != nil {
			return fmt.Errorf("encode message reasoning: %w", err)
		}
		reasoning = string(raw)
	}
	cost := ""
	if usage.CostUSD != nil {
		cost = *usage.CostUSD
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE messages SET
			text = ?, status = 'complete',
			input_tokens = ?, output_tokens = ?, reasoning_tokens = ?,
			cache_read_tokens = ?, cache_write_tokens = ?, usage_reported = ?,
			total_tokens = ?, non_cached_input_tokens = ?, cost_usd = ?,
			usage_source = ?, provider_id = ?, model_id = ?, variant = ?,
			reasoning_json = ?, updated_ms = ?
		WHERE id = ? AND session_id = ?`,
		completed.Text, usage.InputTokens, usage.OutputTokens, usage.ReasoningTokens,
		usage.CacheReadTokens, usage.CacheWriteTokens, reported,
		usage.TotalTokens, usage.NonCachedInputTokens, cost,
		usage.Source, usage.ProviderID, usage.ModelID, usage.Variant,
		reasoning, e.CreatedMs,
		completed.MessageID, e.SessionID)
	if err != nil {
		return err
	}
	return requireRow(result, completed.MessageID)
}

func projectInboxEnqueued(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	enqueued := data.(*protocol.InboxEnqueuedData)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO inbox_items (id, session_id, message_id, delivery, state, source_type, source_id, created_ms)
		VALUES (?, ?, ?, ?, 'pending', ?, ?, ?)`,
		enqueued.ItemID, e.SessionID, enqueued.MessageID, enqueued.Delivery,
		nullString(enqueued.SourceType), nullString(enqueued.SourceID), e.CreatedMs)
	if err != nil {
		return fmt.Errorf("insert inbox item: %w", err)
	}
	return nil
}

func projectInboxDelivered(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	delivered := data.(*protocol.InboxDeliveredData)
	result, err := tx.ExecContext(ctx, `
		UPDATE inbox_items SET state = 'delivering', execution_id = ?
		WHERE id = ? AND session_id = ? AND state = 'pending'`,
		delivered.ExecutionID, delivered.ItemID, e.SessionID)
	if err != nil {
		return err
	}
	return requireRow(result, delivered.ItemID)
}

func projectInboxConsumed(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	consumed := data.(*protocol.InboxConsumedData)
	result, err := tx.ExecContext(ctx, `
		UPDATE inbox_items SET state = 'consumed'
		WHERE id = ? AND session_id = ?`,
		consumed.ItemID, e.SessionID)
	if err != nil {
		return err
	}
	return requireRow(result, consumed.ItemID)
}

func projectInboxReset(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	reset := data.(*protocol.InboxResetData)
	result, err := tx.ExecContext(ctx, `
		UPDATE inbox_items SET state = 'pending', execution_id = NULL
		WHERE id = ? AND session_id = ?`,
		reset.ItemID, e.SessionID)
	if err != nil {
		return err
	}
	return requireRow(result, reset.ItemID)
}

func projectExecutionStarted(ctx context.Context, tx *sql.Tx, e *Event) error {
	if _, err := protocol.DecodeEventData(e.Type, e.Version, e.Data); err != nil {
		return err
	}
	// The started event's ID names the execution, so later facts correlate to
	// it without a separate identifier.
	_, err := tx.ExecContext(ctx, `
		INSERT INTO executions (id, session_id, status, started_ms)
		VALUES (?, ?, 'running', ?)`, e.ID, e.SessionID, e.CreatedMs)
	if err != nil {
		return fmt.Errorf("insert execution: %w", err)
	}
	result, err := tx.ExecContext(ctx,
		`UPDATE sessions SET status = ?, updated_ms = ? WHERE id = ?`,
		StatusBusy, e.CreatedMs, e.SessionID)
	if err != nil {
		return err
	}
	return requireRow(result, e.SessionID)
}

func projectExecutionTerminal(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}

	var status, reason, code, message any
	switch terminal := data.(type) {
	case *protocol.ExecutionSucceededData:
		status = protocol.ExecutionStatusSucceeded
	case *protocol.ExecutionFailedData:
		status = protocol.ExecutionStatusFailed
		code, message = terminal.Code, terminal.Message
	case *protocol.ExecutionInterruptedData:
		status = protocol.ExecutionStatusInterrupted
		if terminal.Reason != "" {
			reason = terminal.Reason
		}
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE executions SET status = ?, reason = ?, code = ?, message = ?, ended_ms = ?
		WHERE session_id = ? AND status = 'running'`,
		status, reason, code, message, e.CreatedMs, e.SessionID)
	if err != nil {
		return err
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if updated != 1 {
		return fmt.Errorf("state: terminal %s without exactly one open execution (matched %d)", e.Type, updated)
	}
	result, err = tx.ExecContext(ctx,
		`UPDATE sessions SET status = ?, updated_ms = ? WHERE id = ?`,
		StatusIdle, e.CreatedMs, e.SessionID)
	if err != nil {
		return err
	}
	return requireRow(result, e.SessionID)
}
