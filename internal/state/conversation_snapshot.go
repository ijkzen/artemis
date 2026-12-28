package state

import (
	"context"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// ConversationSnapshot is one consistent point-in-time cut of the conversation
// projections read inside a single query_only read transaction on the reader
// pool (so concurrent message/tool writers cannot mix torn states across the
// five queries). When BoundarySeq > 0 (latest completed compaction is checkpoint
// mode with a positive boundary), pre-boundary messages, creation sequences,
// notices, attachments, and tool events are filtered out in SQL. Non-checkpoint
// (legacy structured) rows and non-positive boundaries use the full-load
// compatibility branch so legacy recent-context serialization and FirstKept
// index fallback still have every row they read.
type ConversationSnapshot struct {
	Messages    []Message
	Exchanges   []ToolExchange
	Latest      *Compaction
	Seqs        map[string]int64
	Notices     map[string]string
	BoundarySeq int64
}

// ReadConversation loads the conversation snapshot in one read-only transaction.
// For checkpoint boundaries it returns exactly the messages whose creation seq
// is > boundarySeq (the same predicate activeHistory applies), and their tool
// exchanges (whose tool.called/success/failed events all follow message.started
// and therefore also have seq > boundarySeq).
func (s *Store) ReadConversation(ctx context.Context, sessionID string) (*ConversationSnapshot, error) {
	tx, err := s.Read.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("state: begin conversation read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	latest, err := s.latestCompaction(ctx, tx, sessionID)
	if errors.Is(err, ErrNotFound) {
		latest = nil
	} else if err != nil {
		return nil, err
	}

	boundarySeq := int64(0)
	if latest != nil && latest.Mode == CompactionModeCheckpoint {
		// Exact formula of agent's checkpoint activeHistory boundary.
		boundarySeq = latest.StartSeq
		if latest.ThroughSeq > 0 {
			boundarySeq = latest.ThroughSeq
		}
		if boundarySeq < 0 {
			boundarySeq = 0
		}
	}

	out := &ConversationSnapshot{Latest: latest, BoundarySeq: boundarySeq}
	if boundarySeq > 0 {
		out.Messages, err = listActiveTailMessages(ctx, tx, sessionID, boundarySeq)
		if err != nil {
			return nil, err
		}
		attachments, aerr := queryMessageAttachments(ctx, tx, sessionID,
			`AND ar.ref_id IN (
				SELECT json_extract(events.data_json, '$.messageID') FROM events
				WHERE events.session_id = ? AND events.type IN (?, ?) AND events.seq > ?
			)`,
			sessionID, protocol.EventMessageCreated, protocol.EventMessageStarted, boundarySeq)
		if aerr != nil {
			return nil, aerr
		}
		attachMessages(out.Messages, attachments)

		keep := make(map[string]bool, len(out.Messages))
		for i := range out.Messages {
			keep[out.Messages[i].ID] = true
		}
		scanned, xerr := toolExchanges(ctx, tx, sessionID, boundarySeq)
		if xerr != nil {
			return nil, xerr
		}
		for _, ex := range scanned {
			if keep[ex.MessageID] {
				out.Exchanges = append(out.Exchanges, ex)
			}
		}
		out.Seqs, err = messageCreationSeqs(ctx, tx, sessionID, boundarySeq)
		if err != nil {
			return nil, err
		}
		out.Notices, err = messageNotices(ctx, tx, sessionID, boundarySeq)
		if err != nil {
			return nil, err
		}
		return out, nil
	}

	// Full / legacy compatibility branch inside the same read transaction.
	messages, err := listMessages(ctx, tx, sessionID)
	if err != nil {
		return nil, err
	}
	attachments, err := messageAttachments(ctx, tx, sessionID)
	if err != nil {
		return nil, err
	}
	attachMessages(messages, attachments)
	out.Messages = messages

	out.Exchanges, err = toolExchanges(ctx, tx, sessionID, 0)
	if err != nil {
		return nil, err
	}
	out.Seqs, err = messageCreationSeqs(ctx, tx, sessionID, 0)
	if err != nil {
		return nil, err
	}
	out.Notices, err = messageNotices(ctx, tx, sessionID, 0)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func listActiveTailMessages(ctx context.Context, q queryContexter, sessionID string, afterSeq int64) ([]Message, error) {
	rows, err := q.QueryContext(ctx, messageSelect+`
		WHERE session_id = ? AND id IN (
			SELECT json_extract(events.data_json, '$.messageID') FROM events
			WHERE events.session_id = ? AND events.type IN (?, ?) AND events.seq > ?
		) ORDER BY created_ms, id`,
		sessionID, sessionID, protocol.EventMessageCreated, protocol.EventMessageStarted, afterSeq)
	if err != nil {
		return nil, fmt.Errorf("state: list active tail messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanMessages(rows)
}
