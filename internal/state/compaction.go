package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// Compaction is one durable compaction record, projected from its
// session.compacted event. Summary replaces every message before
// FirstKeptMessageID for later model requests; the messages themselves stay in
// the projection and the log.
type Compaction struct {
	ID        string
	SessionID string
	// Agent names the hidden profile that generated the summary.
	Agent string
	// Trigger is what caused the compaction.
	Trigger protocol.CompactionTrigger
	// Summary is the Markdown summary with the fixed headings.
	Summary string
	// FirstKeptMessageID is the user message the kept window starts at.
	FirstKeptMessageID string
	// SummarizedThroughMessageID is the newest message before the kept window.
	SummarizedThroughMessageID string
	// BeforeTokens and AfterTokens are estimated context sizes.
	BeforeTokens int64
	AfterTokens  int64
	CreatedMs    int64
}

// CompactionInput is one compaction to record.
type CompactionInput struct {
	Agent                      string
	Trigger                    protocol.CompactionTrigger
	Summary                    string
	FirstKeptMessageID         string
	SummarizedThroughMessageID string
	BeforeTokens               int64
	AfterTokens                int64
}

// compactionProjections registers the durable compaction event shape.
var compactionProjections = map[eventKey]projection{
	{protocol.EventSessionCompacted, protocol.EventVersion1}: {apply: projectSessionCompacted},
}

func init() {
	for key, p := range compactionProjections {
		projections[key] = p
	}
}

// LatestCompactionSeq returns the sequence of the session's newest
// session.compacted event. ok is false when the session has never compacted.
// A revert boundary at or before it would truncate messages the summary still
// replaces, so the runtime refuses it.
func (s *Store) LatestCompactionSeq(ctx context.Context, sessionID string) (seq int64, ok bool, err error) {
	err = s.Read.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(seq), 0) FROM events WHERE session_id = ? AND type = ?`,
		sessionID, protocol.EventSessionCompacted,
	).Scan(&seq)
	if err != nil {
		return 0, false, fmt.Errorf("state: read latest compaction sequence: %w", err)
	}
	return seq, seq > 0, nil
}

// AppendCompaction records one session.compacted event and returns the stored
// record. The kept window must start at a user message of the same session,
// and the summarized-through message must precede it, so a projection rebuild
// can always apply the record.
func (s *Store) AppendCompaction(ctx context.Context, sessionID string, input CompactionInput) (*Compaction, error) {
	if !input.Trigger.Valid() {
		return nil, fmt.Errorf("state: append compaction: unknown trigger %q", input.Trigger)
	}
	if input.Summary == "" {
		return nil, fmt.Errorf("state: append compaction: summary is empty")
	}
	if input.Agent == "" {
		return nil, fmt.Errorf("state: append compaction: agent is empty")
	}
	if input.BeforeTokens < 0 || input.AfterTokens < 0 {
		return nil, fmt.Errorf("state: append compaction: token estimates must not be negative")
	}

	id := protocol.NewID(protocol.PrefixCompaction)
	data, err := json.Marshal(protocol.SessionCompactedData{
		CompactionID:               id,
		Agent:                      input.Agent,
		Trigger:                    input.Trigger,
		Summary:                    input.Summary,
		FirstKeptMessageID:         input.FirstKeptMessageID,
		SummarizedThroughMessageID: input.SummarizedThroughMessageID,
		BeforeTokens:               input.BeforeTokens,
		AfterTokens:                input.AfterTokens,
	})
	if err != nil {
		return nil, fmt.Errorf("state: encode session.compacted: %w", err)
	}

	var record Compaction
	err = s.write(ctx, func(ctx context.Context, w *writeTx) error {
		first, err := readMessage(ctx, w.tx, input.FirstKeptMessageID)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return fmt.Errorf("%w: first kept message %s", ErrNotFound, input.FirstKeptMessageID)
			}
			return err
		}
		if first.SessionID != sessionID || first.Role != protocol.MessageRoleUser ||
			first.Status != protocol.MessageStatusComplete {
			return fmt.Errorf("state: append compaction: %s is not a complete user message of %s",
				input.FirstKeptMessageID, sessionID)
		}
		through, err := readMessage(ctx, w.tx, input.SummarizedThroughMessageID)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return fmt.Errorf("%w: summarized-through message %s", ErrNotFound, input.SummarizedThroughMessageID)
			}
			return err
		}
		if through.SessionID != sessionID {
			return fmt.Errorf("state: append compaction: %s belongs to another session",
				input.SummarizedThroughMessageID)
		}
		if !messagePrecedes(*through, *first) {
			return fmt.Errorf("state: append compaction: summarized-through message %s does not precede %s",
				through.ID, first.ID)
		}

		event, err := w.append(ctx, sessionID, protocol.EventSessionCompacted, protocol.EventVersion1, data,
			projections[eventKey{protocol.EventSessionCompacted, protocol.EventVersion1}])
		if err != nil {
			return err
		}
		record = Compaction{
			ID:                         id,
			SessionID:                  sessionID,
			Agent:                      input.Agent,
			Trigger:                    input.Trigger,
			Summary:                    input.Summary,
			FirstKeptMessageID:         input.FirstKeptMessageID,
			SummarizedThroughMessageID: input.SummarizedThroughMessageID,
			BeforeTokens:               input.BeforeTokens,
			AfterTokens:                input.AfterTokens,
			CreatedMs:                  event.CreatedMs,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &record, nil
}

// messagePrecedes reports whether a comes before b in the projection's message
// order (created_ms, id).
func messagePrecedes(a, b Message) bool {
	if a.CreatedMs != b.CreatedMs {
		return a.CreatedMs < b.CreatedMs
	}
	return a.ID < b.ID
}

// ListCompactions returns every compaction of the session, oldest first.
func (s *Store) ListCompactions(ctx context.Context, sessionID string) ([]Compaction, error) {
	return listCompactions(ctx, s.Read, sessionID)
}

// LatestCompaction returns the session's newest compaction, or an error
// wrapping ErrNotFound when it has none.
func (s *Store) LatestCompaction(ctx context.Context, sessionID string) (*Compaction, error) {
	return scanCompaction(s.Read.QueryRowContext(ctx, compactionSelect+`
		WHERE session_id = ? ORDER BY created_ms DESC, id DESC LIMIT 1`, sessionID))
}

const compactionSelect = `
	SELECT id, session_id, agent, trigger, summary, first_kept_message_id,
	       summarized_through_message_id, before_tokens, after_tokens, created_ms
	FROM compactions`

func listCompactions(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, sessionID string) ([]Compaction, error) {
	rows, err := q.QueryContext(ctx, compactionSelect+`
		WHERE session_id = ? ORDER BY created_ms, id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: list compactions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var compactions []Compaction
	for rows.Next() {
		compaction, err := scanCompaction(rows)
		if err != nil {
			return nil, err
		}
		compactions = append(compactions, *compaction)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read compactions: %w", err)
	}
	return compactions, nil
}

func scanCompaction(row scanner) (*Compaction, error) {
	var c Compaction
	err := row.Scan(&c.ID, &c.SessionID, &c.Agent, &c.Trigger, &c.Summary,
		&c.FirstKeptMessageID, &c.SummarizedThroughMessageID,
		&c.BeforeTokens, &c.AfterTokens, &c.CreatedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: compaction", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read compaction: %w", err)
	}
	return &c, nil
}

func projectSessionCompacted(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	compacted := data.(*protocol.SessionCompactedData)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO compactions (id, session_id, agent, trigger, summary,
			first_kept_message_id, summarized_through_message_id,
			before_tokens, after_tokens, created_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		compacted.CompactionID, e.SessionID, compacted.Agent, compacted.Trigger,
		compacted.Summary, compacted.FirstKeptMessageID, compacted.SummarizedThroughMessageID,
		compacted.BeforeTokens, compacted.AfterTokens, e.CreatedMs)
	if err != nil {
		return fmt.Errorf("insert compaction: %w", err)
	}
	return nil
}
