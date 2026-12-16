package state

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// Tool projections register the durable tool event shapes. Tool calls are
// content parts of a session message, not rows of their own: the log is the
// only place a call's input and result are stored.
var toolProjections = map[eventKey]projection{
	{protocol.EventToolCalled, protocol.EventVersion1}:  {apply: projectNothing},
	{protocol.EventToolSuccess, protocol.EventVersion1}: {apply: projectNothing},
	{protocol.EventToolFailed, protocol.EventVersion1}:  {apply: projectNothing},
}

func init() {
	for key, p := range toolProjections {
		projections[key] = p
	}
}

// ToolExchange is one tool call reconstructed from the durable log.
type ToolExchange struct {
	// MessageID is the assistant message that emitted the call.
	MessageID      string
	ToolCallID     string
	ProviderCallID string
	Tool           string
	// Title is the call's short display title, when the protocol supplied
	// one.
	Title string
	Input json.RawMessage
	// Meta is provider-owned replay data for the call, when the protocol
	// supplied any.
	Meta *protocol.ProviderMetaData
	// Status is empty while the call has no terminal fact.
	Status string
	// DurationMs is the terminal fact's wall-clock duration.
	DurationMs int64
	Content    []protocol.ToolContentPart
	// Metadata is the terminal fact's structured result metadata, when the
	// tool recorded one.
	Metadata json.RawMessage
	Error    *protocol.ToolErrorData
}

// ToolExchanges returns the session's tool calls in call order, with their
// terminal result when one is recorded. A call with an empty Status is open:
// crash recovery closes those with server_restarted before serving.
func (s *Store) ToolExchanges(ctx context.Context, sessionID string) ([]ToolExchange, error) {
	rows, err := s.Read.QueryContext(ctx, `
		SELECT type, version, data_json FROM events
		WHERE session_id = ? AND type IN (?, ?, ?)
		ORDER BY seq`, sessionID,
		protocol.EventToolCalled, protocol.EventToolSuccess, protocol.EventToolFailed)
	if err != nil {
		return nil, fmt.Errorf("state: read tool exchanges: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var exchanges []ToolExchange
	index := map[string]int{}
	for rows.Next() {
		var eventType, raw string
		var version int64
		if err := rows.Scan(&eventType, &version, &raw); err != nil {
			return nil, fmt.Errorf("state: read tool event: %w", err)
		}
		data, err := protocol.DecodeEventData(eventType, version, []byte(raw))
		if err != nil {
			return nil, fmt.Errorf("state: decode tool event: %w", err)
		}
		switch typed := data.(type) {
		case *protocol.ToolCalledData:
			index[typed.ToolCallID] = len(exchanges)
			exchanges = append(exchanges, ToolExchange{
				MessageID:      typed.MessageID,
				ToolCallID:     typed.ToolCallID,
				ProviderCallID: typed.ProviderCallID,
				Tool:           typed.Tool,
				Title:          typed.Title,
				Input:          typed.Input,
				Meta:           typed.ProviderMeta,
			})
		case *protocol.ToolSuccessData:
			i, ok := index[typed.ToolCallID]
			if !ok {
				continue
			}
			exchanges[i].Status = "completed"
			exchanges[i].Content = typed.Content
			exchanges[i].DurationMs = typed.DurationMs
			exchanges[i].Metadata = typed.Metadata
			exchanges[i].Error = nil
		case *protocol.ToolFailedData:
			i, ok := index[typed.ToolCallID]
			if !ok {
				continue
			}
			exchanges[i].Status = "error"
			exchanges[i].Content = typed.Content
			exchanges[i].DurationMs = typed.DurationMs
			failure := typed.Error
			exchanges[i].Error = &failure
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read tool exchanges: %w", err)
	}
	return exchanges, nil
}

// OpenToolCalls returns the tool calls of the session that have no terminal
// fact, in call order.
func (s *Store) OpenToolCalls(ctx context.Context, sessionID string) ([]ToolExchange, error) {
	exchanges, err := s.ToolExchanges(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	open := exchanges[:0]
	for _, exchange := range exchanges {
		if exchange.Status == "" {
			open = append(open, exchange)
		}
	}
	return open, nil
}
