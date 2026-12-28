package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

const compactionSchemaVersion = 36

const (
	CompactionModeStructured = "structured"
	CompactionModeCheckpoint = "checkpoint"
)

// Compaction is one durable compaction row, projected from its lifecycle
// events. In checkpoint mode Summary and Recent form one
// <conversation-checkpoint> user message; messages after ThroughSeq (the
// covered boundary) are appended after it. Summary never deletes historical messages or events.
type Compaction struct {
	ID           string
	SessionID    string
	Agent        string
	Trigger      protocol.CompactionTrigger
	Status       protocol.CompactionStatus
	Summary      string
	Recent       string
	Model        string
	Mode         string
	InputID      string
	ErrorCode    string
	ErrorMessage string
	Usage        *protocol.UsageData
	// StartSeq is the event sequence that opened the row (the checkpoint
	// boundary). For legacy rows it is the session.compacted sequence.
	StartSeq   int64
	ThroughSeq int64
	// FirstKeptMessageID is the legacy structured boundary (or first recent
	// entry anchor for checkpoint rows); kept for wire and display compat.
	FirstKeptMessageID         string
	SummarizedThroughMessageID string
	BeforeTokens               int64
	AfterTokens                int64
	CreatedMs                  int64
	CompletedMs                int64
}

// CompactionInput is one completed compaction to record directly.
type CompactionInput struct {
	ID                         string
	Agent                      string
	Trigger                    protocol.CompactionTrigger
	Summary                    string
	Recent                     string
	Model                      string
	Mode                       string
	InputID                    string
	Usage                      *protocol.UsageData
	FirstKeptMessageID         string
	SummarizedThroughMessageID string
	BeforeTokens               int64
	AfterTokens                int64
}

// CompactionBeginInput opens a durable running compaction.
type CompactionBeginInput struct {
	ID                         string
	Agent                      string
	Trigger                    protocol.CompactionTrigger
	Summary                    string
	Recent                     string
	Model                      string
	InputID                    string
	FirstKeptMessageID         string
	SummarizedThroughMessageID string
	BeforeTokens               int64
	ThroughSeq                 int64
}

// CompactionCompleteInput completes a running (or new) checkpoint compaction.
type CompactionCompleteInput = CompactionInput

// CompactionFailInput fails a running (or new) compaction and settles its control.
type CompactionFailInput struct {
	Agent                      string
	Trigger                    protocol.CompactionTrigger
	Model                      string
	InputID                    string
	ErrorCode                  string
	ErrorMessage               string
	Usage                      *protocol.UsageData
	FirstKeptMessageID         string
	SummarizedThroughMessageID string
	BeforeTokens               int64
	AfterTokens                int64
}

var compactionProjections = map[eventKey]projection{
	{protocol.EventSessionCompactionStarted, protocol.EventVersion1}: {apply: projectSessionCompactionStarted},
	{protocol.EventSessionCompacted, protocol.EventVersion1}:         {apply: projectSessionCompacted},
	{protocol.EventSessionCompactionFailed, protocol.EventVersion1}:  {apply: projectSessionCompactionFailed},
}

func init() {
	for key, p := range compactionProjections {
		projections[key] = p
	}
}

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

// BeginCompaction opens one running checkpoint row and marks its manual
// control running in the same transaction.
func (s *Store) BeginCompaction(ctx context.Context, sessionID string, input CompactionBeginInput) (*Compaction, error) {
	if s.SchemaVersion < compactionSchemaVersion {
		return nil, fmt.Errorf("state: begin compaction requires schema %d", compactionSchemaVersion)
	}
	if !input.Trigger.Valid() {
		return nil, fmt.Errorf("state: begin compaction: unknown trigger %q", input.Trigger)
	}
	if input.Agent == "" {
		return nil, fmt.Errorf("state: begin compaction: agent is empty")
	}
	if input.BeforeTokens < 0 {
		return nil, fmt.Errorf("state: begin compaction: before tokens must not be negative")
	}
	if input.ID == "" {
		input.ID = protocol.NewID(protocol.PrefixCompaction)
	}
	data, err := json.Marshal(protocol.SessionCompactionStartedData{
		CompactionID:               input.ID,
		Agent:                      input.Agent,
		Trigger:                    input.Trigger,
		Summary:                    input.Summary,
		Recent:                     input.Recent,
		Model:                      input.Model,
		InputID:                    input.InputID,
		FirstKeptMessageID:         input.FirstKeptMessageID,
		SummarizedThroughMessageID: input.SummarizedThroughMessageID,
		BeforeTokens:               input.BeforeTokens,
		ThroughSeq:                 input.ThroughSeq,
	})
	if err != nil {
		return nil, fmt.Errorf("state: encode session.compaction.started: %w", err)
	}
	err = s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := s.readSession(ctx, w.tx, sessionID); err != nil {
			return err
		}
		if _, err := w.append(ctx, sessionID, protocol.EventSessionCompactionStarted, protocol.EventVersion1, data,
			projections[eventKey{protocol.EventSessionCompactionStarted, protocol.EventVersion1}]); err != nil {
			return err
		}
		if input.InputID != "" {
			if _, err := w.tx.ExecContext(ctx, `
				UPDATE session_compaction_controls SET state = 'running'
				WHERE id = ? AND session_id = ? AND state = 'pending'`, input.InputID, sessionID); err != nil {
				return fmt.Errorf("state: mark compaction control running: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetCompaction(ctx, input.ID)
}

// AppendCompaction records a completed compaction. Calls with the zero Mode
// keep the legacy single-event structured form and its boundary validation.
// Mode checkpoint writes a checkpoint row directly without requiring a kept
// user message.
func (s *Store) AppendCompaction(ctx context.Context, sessionID string, input CompactionInput) (*Compaction, error) {
	if input.Mode == CompactionModeCheckpoint {
		if input.ID == "" {
			input.ID = protocol.NewID(protocol.PrefixCompaction)
		}
		return s.CompleteCompaction(ctx, sessionID, CompactionCompleteInput(input))
	}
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
	input.Mode = CompactionModeStructured
	id := protocol.NewID(protocol.PrefixCompaction)

	var record Compaction
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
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
		data, err := json.Marshal(compactedDataFromInput(input, id))
		if err != nil {
			return fmt.Errorf("state: encode session.compacted: %w", err)
		}
		if _, err := w.append(ctx, sessionID, protocol.EventSessionCompacted, protocol.EventVersion1, data,
			projections[eventKey{protocol.EventSessionCompacted, protocol.EventVersion1}]); err != nil {
			return err
		}
		stored, err := readCompaction(ctx, w.tx, id)
		if err != nil {
			return err
		}
		record = *stored
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &record, nil
}

func compactedDataFromInput(input CompactionInput, id string) protocol.SessionCompactedData {
	mode := input.Mode
	if mode == "" {
		mode = CompactionModeStructured
	}
	return protocol.SessionCompactedData{
		CompactionID:               id,
		Agent:                      input.Agent,
		Trigger:                    input.Trigger,
		Summary:                    input.Summary,
		Recent:                     input.Recent,
		Model:                      input.Model,
		Mode:                       mode,
		InputID:                    input.InputID,
		Usage:                      input.Usage,
		FirstKeptMessageID:         input.FirstKeptMessageID,
		SummarizedThroughMessageID: input.SummarizedThroughMessageID,
		BeforeTokens:               input.BeforeTokens,
		AfterTokens:                input.AfterTokens,
	}
}

// CompleteCompaction settles a running compaction as completed and closes its
// manual control in the same transaction. Repeated calls are idempotent.
func (s *Store) CompleteCompaction(ctx context.Context, sessionID string, input CompactionCompleteInput) (*Compaction, error) {
	if s.SchemaVersion < compactionSchemaVersion {
		return nil, fmt.Errorf("state: complete compaction requires schema %d", compactionSchemaVersion)
	}
	if input.ID == "" {
		return nil, fmt.Errorf("state: complete compaction: id is empty")
	}
	if !input.Trigger.Valid() {
		return nil, fmt.Errorf("state: complete compaction: unknown trigger %q", input.Trigger)
	}
	if input.Summary == "" {
		return nil, fmt.Errorf("state: complete compaction: summary is empty")
	}
	if input.Agent == "" {
		input.Agent = CompactionDefaultAgent
	}
	if input.Mode == "" {
		input.Mode = CompactionModeCheckpoint
	}
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		existing, readErr := readCompaction(ctx, w.tx, input.ID)
		if readErr != nil && !errors.Is(readErr, ErrNotFound) {
			return readErr
		}
		if existing != nil && existing.Status == protocol.CompactionStatusCompleted {
			return finishCompactionControl(ctx, w.tx, input.ID, input.InputID, "completed", "", "", nowMs())
		}
		if existing != nil {
			if existing.Trigger != "" {
				input.Trigger = existing.Trigger
			}
			if input.FirstKeptMessageID == "" {
				input.FirstKeptMessageID = existing.FirstKeptMessageID
			}
			if input.SummarizedThroughMessageID == "" {
				input.SummarizedThroughMessageID = existing.SummarizedThroughMessageID
			}
			if input.Recent == "" {
				input.Recent = existing.Recent
			}
			if input.BeforeTokens == 0 {
				input.BeforeTokens = existing.BeforeTokens
			}
		}
		data, err := json.Marshal(compactedDataFromInput(input, input.ID))
		if err != nil {
			return fmt.Errorf("state: encode session.compacted: %w", err)
		}
		if _, err := w.append(ctx, sessionID, protocol.EventSessionCompacted, protocol.EventVersion1, data,
			projections[eventKey{protocol.EventSessionCompacted, protocol.EventVersion1}]); err != nil {
			return err
		}
		return finishCompactionControl(ctx, w.tx, input.ID, input.InputID, "completed", "", "", nowMs())
	})
	if err != nil {
		return nil, err
	}
	return s.GetCompaction(ctx, input.ID)
}

const CompactionDefaultAgent = "compaction"

// FailCompaction settles a running compaction as failed and marks its manual
// control failed in the same transaction. Repeated calls are idempotent.
func (s *Store) FailCompaction(ctx context.Context, sessionID string, id string, input CompactionFailInput) (*Compaction, error) {
	if s.SchemaVersion < compactionSchemaVersion {
		return nil, fmt.Errorf("state: fail compaction requires schema %d", compactionSchemaVersion)
	}
	if id == "" {
		return nil, fmt.Errorf("state: fail compaction: id is empty")
	}
	if !input.Trigger.Valid() {
		input.Trigger = protocol.CompactionTriggerManual
	}
	if input.ErrorCode == "" {
		input.ErrorCode = "compaction.failed"
	}
	if input.Agent == "" {
		input.Agent = CompactionDefaultAgent
	}
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		existing, readErr := readCompaction(ctx, w.tx, id)
		if readErr != nil && !errors.Is(readErr, ErrNotFound) {
			return readErr
		}
		if existing != nil {
			if existing.Status == protocol.CompactionStatusFailed || existing.Status == protocol.CompactionStatusCompleted {
				return finishCompactionControl(ctx, w.tx, id, input.InputID, controlStateForStatus(existing.Status), "", "", nowMs())
			}
			input.Trigger = existing.Trigger
			if input.Model == "" {
				input.Model = existing.Model
			}
			if input.InputID == "" {
				input.InputID = existing.InputID
			}
			if input.FirstKeptMessageID == "" {
				input.FirstKeptMessageID = existing.FirstKeptMessageID
			}
			if input.SummarizedThroughMessageID == "" {
				input.SummarizedThroughMessageID = existing.SummarizedThroughMessageID
			}
			if input.BeforeTokens == 0 {
				input.BeforeTokens = existing.BeforeTokens
			}
		}
		data, err := json.Marshal(protocol.SessionCompactionFailedData{
			CompactionID:               id,
			Agent:                      input.Agent,
			Trigger:                    input.Trigger,
			InputID:                    input.InputID,
			Model:                      input.Model,
			ErrorCode:                  input.ErrorCode,
			ErrorMessage:               input.ErrorMessage,
			Usage:                      input.Usage,
			FirstKeptMessageID:         input.FirstKeptMessageID,
			SummarizedThroughMessageID: input.SummarizedThroughMessageID,
			BeforeTokens:               input.BeforeTokens,
			AfterTokens:                input.AfterTokens,
		})
		if err != nil {
			return fmt.Errorf("state: encode session.compaction.failed: %w", err)
		}
		if _, err := w.append(ctx, sessionID, protocol.EventSessionCompactionFailed, protocol.EventVersion1, data,
			projections[eventKey{protocol.EventSessionCompactionFailed, protocol.EventVersion1}]); err != nil {
			return err
		}
		return finishCompactionControl(ctx, w.tx, id, input.InputID, "failed", input.ErrorCode, input.ErrorMessage, nowMs())
	})
	if err != nil {
		return nil, err
	}
	return s.GetCompaction(ctx, id)
}

func controlStateForStatus(status protocol.CompactionStatus) string {
	if status == protocol.CompactionStatusCompleted {
		return "completed"
	}
	return "failed"
}

func finishCompactionControl(ctx context.Context, tx *sql.Tx, compactionID, inputID, state, code, message string, finishedMs int64) error {
	controlID := inputID
	if controlID == "" {
		controlID = compactionID
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE session_compaction_controls
		SET state = ?, finished_ms = ?, error_code = ?, error_message = ?
		WHERE id = ? AND state IN ('pending', 'running')`,
		state, finishedMs, code, message, controlID)
	if err != nil {
		return fmt.Errorf("state: finish compaction control: %w", err)
	}
	return nil
}

func messagePrecedes(a, b Message) bool {
	if a.CreatedMs != b.CreatedMs {
		return a.CreatedMs < b.CreatedMs
	}
	return a.ID < b.ID
}

func (s *Store) ListCompactions(ctx context.Context, sessionID string) ([]Compaction, error) {
	return listCompactions(ctx, s.Read, sessionID)
}

// LatestCompaction returns the session's newest completed compaction. Running
// and failed attempts never bound model context.
func (s *Store) LatestCompaction(ctx context.Context, sessionID string) (*Compaction, error) {
	return s.latestCompaction(ctx, s.Read, sessionID)
}

func (s *Store) latestCompaction(ctx context.Context, q queryRower, sessionID string) (*Compaction, error) {
	if s.SchemaVersion < compactionSchemaVersion {
		return scanLegacyCompaction(q.QueryRowContext(ctx, compactionSelectLegacy+`
			WHERE session_id = ? ORDER BY created_ms DESC, id DESC LIMIT 1`, sessionID))
	}
	return scanCompaction(q.QueryRowContext(ctx, compactionSelect+`
		WHERE session_id = ? AND status = 'completed'
		ORDER BY start_seq DESC, created_ms DESC, id DESC LIMIT 1`, sessionID))
}

func (s *Store) GetCompaction(ctx context.Context, id string) (*Compaction, error) {
	if s.SchemaVersion < compactionSchemaVersion {
		return scanLegacyCompaction(s.Read.QueryRowContext(ctx, compactionSelectLegacy+`
			WHERE id = ?`, id))
	}
	return scanCompaction(s.Read.QueryRowContext(ctx, compactionSelect+` WHERE id = ?`, id))
}

func readCompaction(ctx context.Context, q queryRower, id string) (*Compaction, error) {
	return scanCompaction(q.QueryRowContext(ctx, compactionSelect+` WHERE id = ?`, id))
}

const compactionSelect = `
	SELECT id, session_id, agent, trigger, status, summary, recent, model, mode,
	       input_id, error_code, error_message, usage_json, start_seq, through_seq,
	       first_kept_message_id, summarized_through_message_id,
	       before_tokens, after_tokens, created_ms, completed_ms
	FROM compactions`

const compactionSelectLegacy = `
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
	var status, mode, usageJSON string
	var completedMs int64
	err := row.Scan(&c.ID, &c.SessionID, &c.Agent, &c.Trigger, &status, &c.Summary,
		&c.Recent, &c.Model, &mode, &c.InputID, &c.ErrorCode, &c.ErrorMessage, &usageJSON, &c.StartSeq, &c.ThroughSeq,
		&c.FirstKeptMessageID, &c.SummarizedThroughMessageID,
		&c.BeforeTokens, &c.AfterTokens, &c.CreatedMs, &completedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: compaction", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read compaction: %w", err)
	}
	c.Status = protocol.CompactionStatus(status)
	c.Mode = mode
	c.CompletedMs = completedMs
	if usageJSON != "" {
		var usage protocol.UsageData
		if json.Unmarshal([]byte(usageJSON), &usage) == nil {
			c.Usage = &usage
		}
	}
	return &c, nil
}

func scanLegacyCompaction(row scanner) (*Compaction, error) {
	var c Compaction
	err := row.Scan(&c.ID, &c.SessionID, &c.Agent, &c.Trigger, &c.Summary,
		&c.FirstKeptMessageID, &c.SummarizedThroughMessageID,
		&c.BeforeTokens, &c.AfterTokens, &c.CreatedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: compaction", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read legacy compaction: %w", err)
	}
	c.Status = protocol.CompactionStatusCompleted
	c.Mode = CompactionModeStructured
	c.CompletedMs = c.CreatedMs
	return &c, nil
}

func encodeUsageJSON(usage *protocol.UsageData) string {
	if usage == nil {
		return ""
	}
	raw, err := json.Marshal(usage)
	if err != nil {
		return ""
	}
	return string(raw)
}

func compactionColumnsV2(ctx context.Context, tx *sql.Tx) (bool, error) {
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_table_info('compactions') WHERE name = 'status'`).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

func projectSessionCompactionStarted(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	started := data.(*protocol.SessionCompactionStartedData)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO compactions (id, session_id, agent, trigger, status, summary, recent, model, mode,
			input_id, error_code, error_message, usage_json, start_seq, through_seq,
			first_kept_message_id, summarized_through_message_id, before_tokens, after_tokens,
			created_ms, completed_ms)
		VALUES (?, ?, ?, ?, 'running', ?, ?, ?, 'checkpoint', ?, '', '', '', ?, ?, ?, ?, ?, 0, ?, 0)`,
		started.CompactionID, e.SessionID, started.Agent, started.Trigger, started.Summary,
		started.Recent, started.Model, started.InputID, e.Seq, started.ThroughSeq,
		started.FirstKeptMessageID, started.SummarizedThroughMessageID, started.BeforeTokens, e.CreatedMs)
	if err != nil {
		return fmt.Errorf("insert running compaction: %w", err)
	}
	return nil
}

func projectSessionCompacted(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	compacted := data.(*protocol.SessionCompactedData)
	hasV2, err := compactionColumnsV2(ctx, tx)
	if err != nil {
		return err
	}
	if !hasV2 {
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
	mode := compacted.Mode
	if mode == "" {
		mode = CompactionModeStructured
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO compactions (id, session_id, agent, trigger, status, summary, recent, model, mode,
			input_id, error_code, error_message, usage_json, start_seq, through_seq,
			first_kept_message_id, summarized_through_message_id,
			before_tokens, after_tokens, created_ms, completed_ms)
		VALUES (?, ?, ?, ?, 'completed', ?, ?, ?, ?, ?, '', '', ?, ?, 0, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			agent = excluded.agent, trigger = excluded.trigger, status = 'completed',
			summary = excluded.summary, recent = excluded.recent, model = excluded.model,
			mode = excluded.mode, input_id = excluded.input_id,
			error_code = '', error_message = '', usage_json = excluded.usage_json,
			start_seq = CASE WHEN compactions.start_seq > 0 THEN compactions.start_seq ELSE excluded.start_seq END,
			first_kept_message_id = excluded.first_kept_message_id,
			summarized_through_message_id = excluded.summarized_through_message_id,
			before_tokens = excluded.before_tokens, after_tokens = excluded.after_tokens,
			completed_ms = excluded.completed_ms`,
		compacted.CompactionID, e.SessionID, compacted.Agent, compacted.Trigger,
		compacted.Summary, compacted.Recent, compacted.Model, mode, compacted.InputID,
		encodeUsageJSON(compacted.Usage), e.Seq,
		compacted.FirstKeptMessageID, compacted.SummarizedThroughMessageID,
		compacted.BeforeTokens, compacted.AfterTokens, e.CreatedMs, e.CreatedMs)
	if err != nil {
		return fmt.Errorf("upsert completed compaction: %w", err)
	}
	return nil
}

func projectSessionCompactionFailed(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	failed := data.(*protocol.SessionCompactionFailedData)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO compactions (id, session_id, agent, trigger, status, summary, recent, model, mode,
			input_id, error_code, error_message, usage_json, start_seq, through_seq,
			first_kept_message_id, summarized_through_message_id,
			before_tokens, after_tokens, created_ms, completed_ms)
		VALUES (?, ?, ?, ?, 'failed', '', '', ?, 'checkpoint', ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			status = 'failed', error_code = excluded.error_code, error_message = excluded.error_message,
			usage_json = excluded.usage_json,
			model = CASE WHEN excluded.model != '' THEN excluded.model ELSE compactions.model END,
			input_id = CASE WHEN excluded.input_id != '' THEN excluded.input_id ELSE compactions.input_id END,
			completed_ms = excluded.completed_ms`,
		failed.CompactionID, e.SessionID, failed.Agent, failed.Trigger,
		failed.Model, failed.InputID, failed.ErrorCode, failed.ErrorMessage,
		encodeUsageJSON(failed.Usage), e.Seq,
		failed.FirstKeptMessageID, failed.SummarizedThroughMessageID,
		failed.BeforeTokens, failed.AfterTokens, e.CreatedMs, e.CreatedMs)
	if err != nil {
		return fmt.Errorf("upsert failed compaction: %w", err)
	}
	return nil
}
