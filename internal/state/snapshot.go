package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// Snapshot kinds. A step boundary produces step_start and step_end snapshots.
// revert_original is a legacy kind retained only so historical pre-revert rows
// keep their projection identity; the Runtime never creates new ones.
const (
	SnapshotKindStepStart      = "step_start"
	SnapshotKindStepEnd        = "step_end"
	SnapshotKindRevertOriginal = "revert_original"
)

// Snapshot is one durable step-boundary snapshot record. The tree lives in the
// per-directory snapshot object database; this row carries the opaque ID the
// step events reference and the message boundary recorded with it.
type Snapshot struct {
	ID        string
	SessionID string
	Step      int64
	// StepOrd is the session-wide monotonic ordinal of the step this snapshot
	// belongs to. Step restarts at 1 for every execution, while StepOrd orders
	// steps across executions; the start and end snapshots of one step share it.
	StepOrd int64
	Kind    string
	TreeID  string
	// MessageOrd is how many messages existed at the step boundary.
	MessageOrd int64
	// EventSeq is the step event's sequence; 0 for a legacy revert_original row.
	EventSeq  int64
	Files     []SnapshotFile
	CreatedMs int64
}

// SnapshotFile is one file a snapshot changed relative to the previous
// boundary. Status is added, modified, or deleted.
type SnapshotFile struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// StagedRevert is the legacy file plan and boundary shape stored in
// sessions.revert_json. It is retained read-only to read pre-removal data; the
// Runtime never stages, restores, commits, or clears it, and live operations
// ignore it.
type StagedRevert struct {
	// SnapshotID is the step-boundary snapshot the revert returns to.
	SnapshotID string `json:"snapshotID"`
	Step       int64  `json:"step"`
	// BoundaryEventSeq is the target step event's sequence.
	BoundaryEventSeq int64 `json:"boundaryEventSeq"`
	// TargetTreeID is the Git tree the worktree is restored to.
	TargetTreeID string `json:"targetTreeID"`
	// OriginalSnapshotID and OriginalTreeID pinned the pre-revert files in the
	// former workflow.
	OriginalSnapshotID string         `json:"originalSnapshotID"`
	OriginalTreeID     string         `json:"originalTreeID"`
	MessageOrd         int64          `json:"messageOrd"`
	Files              []SnapshotFile `json:"files"`
	Diff               string         `json:"diff"`
	CreatedMs          int64          `json:"createdMs"`
}

// snapshotProjections registers the step event shapes that carry snapshot
// metadata. A step event without a snapshot writes no row, which is how a
// non-Git session stays snapshots-free without failing.
var snapshotProjections = map[eventKey]projection{
	{protocol.EventStepStarted, protocol.EventVersion1}:            {apply: projectStepStarted},
	{protocol.EventStepEnded, protocol.EventVersion1}:              {apply: projectStepEnded},
	{protocol.EventSessionRevertCommitted, protocol.EventVersion1}: {apply: projectSessionRevertCommitted},
	{protocol.EventSessionRevertCleared, protocol.EventVersion1}:   {apply: projectSessionRevertCleared},
}

func init() {
	for key, p := range snapshotProjections {
		projections[key] = p
	}
}

func projectStepStarted(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	started := data.(*protocol.StepStartedData)
	if started.SnapshotID == "" {
		return nil
	}
	ord, err := messageCount(ctx, tx, e.SessionID)
	if err != nil {
		return err
	}
	return insertSnapshot(ctx, tx, Snapshot{
		ID:         started.SnapshotID,
		SessionID:  e.SessionID,
		Step:       started.Step,
		Kind:       SnapshotKindStepStart,
		TreeID:     started.SnapshotTreeID,
		MessageOrd: ord,
		EventSeq:   e.Seq,
		CreatedMs:  e.CreatedMs,
	})
}

func projectStepEnded(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	ended := data.(*protocol.StepEndedData)
	if ended.SnapshotID == "" {
		return nil
	}
	ord, err := messageCount(ctx, tx, e.SessionID)
	if err != nil {
		return err
	}
	files := make([]SnapshotFile, len(ended.SnapshotFiles))
	for i, file := range ended.SnapshotFiles {
		files[i] = SnapshotFile{Path: file.Path, Status: file.Status}
	}
	return insertSnapshot(ctx, tx, Snapshot{
		ID:         ended.SnapshotID,
		SessionID:  e.SessionID,
		Step:       ended.Step,
		Kind:       SnapshotKindStepEnd,
		TreeID:     ended.SnapshotTreeID,
		MessageOrd: ord,
		EventSeq:   e.Seq,
		Files:      files,
		CreatedMs:  e.CreatedMs,
	})
}

// projectSessionRevertCommitted is a historical compatibility projector: only
// replay, import, fork, or projection maintenance of a recorded
// session.revert.committed event invokes it. No current Runtime path emits it.
func projectSessionRevertCommitted(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	committed := data.(*protocol.SessionRevertCommittedData)

	// Messages are ordered by (created_ms, id); the boundary keeps everything
	// up to and including LastMessageID. An empty LastMessageID keeps nothing.
	if committed.LastMessageID == "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE session_id = ?`, e.SessionID); err != nil {
			return fmt.Errorf("truncate messages: %w", err)
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM messages
			WHERE session_id = ? AND (created_ms > ? OR (created_ms = ? AND id > ?))`,
			e.SessionID, committed.LastMessageMs, committed.LastMessageMs, committed.LastMessageID,
		); err != nil {
			return fmt.Errorf("truncate messages: %w", err)
		}
	}

	// Inbox items follow their message: an item admitted after the boundary
	// goes with the message it carried. Items before the boundary keep their
	// current state.
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM inbox_items
		WHERE session_id = ? AND message_id NOT IN (SELECT id FROM messages WHERE session_id = ?)`,
		e.SessionID, e.SessionID,
	); err != nil {
		return fmt.Errorf("truncate inbox: %w", err)
	}

	if err := restoreTodosAt(ctx, tx, e.SessionID, committed.BoundaryEventSeq, e.CreatedMs); err != nil {
		return err
	}

	// A skill activated after the boundary must not stay active: its body was
	// injected into a conversation the revert removed.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM session_skills WHERE session_id = ? AND event_seq > ?`,
		e.SessionID, committed.BoundaryEventSeq); err != nil {
		return fmt.Errorf("truncate skills: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET revert_json = NULL WHERE id = ?`, e.SessionID); err != nil {
		return fmt.Errorf("clear staged revert: %w", err)
	}
	return nil
}

// projectSessionRevertCleared replays a recorded historical
// session.revert.cleared event so legacy staged data converges to the state the
// log already recorded.
func projectSessionRevertCleared(ctx context.Context, tx *sql.Tx, e *Event) error {
	if _, err := protocol.DecodeEventData(e.Type, e.Version, e.Data); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET revert_json = NULL WHERE id = ?`, e.SessionID); err != nil {
		return fmt.Errorf("clear staged revert: %w", err)
	}
	return nil
}

// restoreTodosAt replaces the session's todo projection with the list carried
// by the newest todo event at or before seq. No event means the list was empty.
func restoreTodosAt(ctx context.Context, tx *sql.Tx, sessionID string, seq, updatedMs int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM todos WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("clear todos: %w", err)
	}
	var raw string
	var version int64
	err := tx.QueryRowContext(ctx, `
		SELECT data_json, version FROM events
		WHERE session_id = ? AND type = ? AND seq <= ?
		ORDER BY seq DESC LIMIT 1`,
		sessionID, protocol.EventTodoUpdated, seq,
	).Scan(&raw, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read todo boundary: %w", err)
	}
	data, err := protocol.DecodeEventData(protocol.EventTodoUpdated, version, []byte(raw))
	if err != nil {
		return err
	}
	updated := data.(*protocol.TodoUpdatedData)
	for position, item := range updated.Todos {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO todos (id, session_id, position, content, status, updated_ms)
			VALUES (?, ?, ?, ?, ?, ?)`,
			item.ID, sessionID, position, item.Content, item.Status, updatedMs,
		); err != nil {
			return fmt.Errorf("insert todo: %w", err)
		}
	}
	return nil
}

func messageCount(ctx context.Context, tx *sql.Tx, sessionID string) (int64, error) {
	var count int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messages WHERE session_id = ?`, sessionID).Scan(&count); err != nil {
		return 0, fmt.Errorf("count messages: %w", err)
	}
	return count, nil
}

// nextStepOrd assigns the session-wide ordinal of a new snapshot. A step has
// exactly two snapshots (start and end), so the two are paired by their equal
// Step number while the current group holds fewer than two rows. A repeated
// Step number with a full group means a new execution restarted the step
// counter, and a different Step number means the next step. A legacy
// revert_original row gets no ordinal.
func nextStepOrd(ctx context.Context, tx *sql.Tx, sessionID string, step int64, kind string) (int64, error) {
	if kind == SnapshotKindRevertOriginal {
		return 0, nil
	}
	var maxOrd, previousStep, previousCount int64
	err := tx.QueryRowContext(ctx, `
		SELECT s.step_ord, s.step,
		       (SELECT COUNT(*) FROM snapshots x
		        WHERE x.session_id = s.session_id AND x.step_ord = s.step_ord)
		FROM snapshots s WHERE s.session_id = ?
		ORDER BY s.step_ord DESC, s.created_ms DESC, s.id DESC LIMIT 1`, sessionID,
	).Scan(&maxOrd, &previousStep, &previousCount)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, nil
	}
	if err != nil {
		return 0, fmt.Errorf("state: read latest step ordinal: %w", err)
	}
	if previousStep == step && previousCount < 2 {
		return maxOrd, nil
	}
	return maxOrd + 1, nil
}

func insertSnapshot(ctx context.Context, tx *sql.Tx, snapshot Snapshot) error {
	if snapshot.CreatedMs == 0 {
		snapshot.CreatedMs = nowMs()
	}
	if snapshot.StepOrd == 0 {
		ord, err := nextStepOrd(ctx, tx, snapshot.SessionID, snapshot.Step, snapshot.Kind)
		if err != nil {
			return err
		}
		snapshot.StepOrd = ord
	}
	files := snapshot.Files
	if files == nil {
		files = []SnapshotFile{}
	}
	raw, err := json.Marshal(files)
	if err != nil {
		return fmt.Errorf("encode snapshot files: %w", err)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO snapshots (id, session_id, step, step_ord, kind, tree_id, message_ord, event_seq, files_json, created_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		snapshot.ID, snapshot.SessionID, snapshot.Step, snapshot.StepOrd, snapshot.Kind, snapshot.TreeID,
		snapshot.MessageOrd, snapshot.EventSeq, string(raw), snapshot.CreatedMs,
	)
	if err != nil {
		return fmt.Errorf("insert snapshot: %w", err)
	}
	return nil
}

// RecordSnapshot stores one snapshot row directly. Step snapshots are normally
// projected from their events; this helper is for non-projected fixtures.
func (s *Store) RecordSnapshot(ctx context.Context, snapshot Snapshot) error {
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := s.readSession(ctx, w.tx, snapshot.SessionID); err != nil {
			return err
		}
		return insertSnapshot(ctx, w.tx, snapshot)
	})
}

// GetSnapshot returns one snapshot by its opaque ID.
func (s *Store) GetSnapshot(ctx context.Context, id string) (*Snapshot, error) {
	return scanSnapshot(s.Read.QueryRowContext(ctx, snapshotSelect+` WHERE id = ?`, id))
}

// ListSnapshots returns the session's snapshots, oldest first.
func (s *Store) ListSnapshots(ctx context.Context, sessionID string) ([]Snapshot, error) {
	rows, err := s.Read.QueryContext(ctx, snapshotSelect+`
		WHERE session_id = ? ORDER BY created_ms, id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: list snapshots: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanSnapshots(rows)
}

const snapshotSelect = `
	SELECT id, session_id, step, step_ord, kind, tree_id, message_ord, event_seq, files_json, created_ms
	FROM snapshots`

func scanSnapshot(row scanner) (*Snapshot, error) {
	var snapshot Snapshot
	var raw string
	err := row.Scan(&snapshot.ID, &snapshot.SessionID, &snapshot.Step, &snapshot.StepOrd,
		&snapshot.Kind, &snapshot.TreeID, &snapshot.MessageOrd, &snapshot.EventSeq, &raw,
		&snapshot.CreatedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: snapshot", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read snapshot: %w", err)
	}
	if err := json.Unmarshal([]byte(raw), &snapshot.Files); err != nil {
		return nil, fmt.Errorf("state: decode snapshot files: %w", err)
	}
	if snapshot.Files == nil {
		snapshot.Files = []SnapshotFile{}
	}
	return &snapshot, nil
}

func scanSnapshots(rows *sql.Rows) ([]Snapshot, error) {
	var snapshots []Snapshot
	for rows.Next() {
		snapshot, err := scanSnapshot(rows)
		if err != nil {
			return nil, err
		}
		snapshots = append(snapshots, *snapshot)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read snapshots: %w", err)
	}
	return snapshots, nil
}

// StagedRevert reads a legacy sessions.revert_json record, or an error wrapping
// ErrNotFound when the session has none. It never restores files or changes
// state; current Runtime operations never consult it.
func (s *Store) StagedRevert(ctx context.Context, sessionID string) (*StagedRevert, error) {
	return readStagedRevert(ctx, s.Read, sessionID)
}

func readStagedRevert(ctx context.Context, q queryRower, sessionID string) (*StagedRevert, error) {
	var raw sql.NullString
	err := q.QueryRowContext(ctx, `SELECT revert_json FROM sessions WHERE id = ?`, sessionID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: session %s", ErrNotFound, sessionID)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read staged revert: %w", err)
	}
	if !raw.Valid || raw.String == "" {
		return nil, fmt.Errorf("%w: session %s", ErrNotFound, sessionID)
	}
	var staged StagedRevert
	if err := json.Unmarshal([]byte(raw.String), &staged); err != nil {
		return nil, fmt.Errorf("state: decode staged revert: %w", err)
	}
	return &staged, nil
}

// DeleteSnapshots removes snapshot rows by ID in one transaction. Snapshot
// trees are never pruned with the rows (OpenCode V2 parity, ADR-0021).
func (s *Store) DeleteSnapshots(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		for _, id := range ids {
			if _, err := w.tx.ExecContext(ctx, `DELETE FROM snapshots WHERE id = ?`, id); err != nil {
				return fmt.Errorf("state: delete snapshot: %w", err)
			}
		}
		return nil
	})
}
