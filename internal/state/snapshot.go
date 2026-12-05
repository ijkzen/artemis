package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// Snapshot kinds. A step boundary produces step_start and step_end snapshots;
// a staged revert adds one revert_original snapshot that pins the files as they
// were before the revert.
const (
	SnapshotKindStepStart      = "step_start"
	SnapshotKindStepEnd        = "step_end"
	SnapshotKindRevertOriginal = "revert_original"
)

// ErrRevertNotStaged reports an operation that needs a staged revert while the
// session has none.
var ErrRevertNotStaged = errors.New("state: no revert is staged")

// Snapshot is one durable step-boundary snapshot record. The tree lives in the
// per-directory snapshot object database; this row carries the opaque ID the
// step events reference and the boundary the revert truncates at.
type Snapshot struct {
	ID        string
	SessionID string
	Step      int64
	// StepOrd is the session-wide monotonic ordinal of the step this snapshot
	// belongs to. Step restarts at 1 for every execution, so retention counts
	// StepOrd instead; the start and end snapshots of one step share it.
	StepOrd int64
	Kind    string
	TreeID  string
	// MessageOrd is how many messages existed at the boundary. A revert keeps
	// exactly these and deletes those created later.
	MessageOrd int64
	// EventSeq is the step event's sequence; 0 for a revert_original row.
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

// StagedRevert is the file plan and boundary of one staged revert, stored on
// the session row. It is written before the files are restored so a crash can
// finish the stage from OriginalSnapshotID.
type StagedRevert struct {
	// SnapshotID is the step-boundary snapshot the revert returns to.
	SnapshotID string `json:"snapshotID"`
	Step       int64  `json:"step"`
	// BoundaryEventSeq is the target step event's sequence.
	BoundaryEventSeq int64 `json:"boundaryEventSeq"`
	// TargetTreeID is the Git tree the worktree is restored to.
	TargetTreeID string `json:"targetTreeID"`
	// OriginalSnapshotID and OriginalTreeID pin the pre-revert files so a
	// clear can restore them.
	OriginalSnapshotID string         `json:"originalSnapshotID"`
	OriginalTreeID     string         `json:"originalTreeID"`
	MessageOrd         int64          `json:"messageOrd"`
	Files              []SnapshotFile `json:"files"`
	Diff               string         `json:"diff"`
	CreatedMs          int64          `json:"createdMs"`
}

// SnapshotEntry is one snapshot joined with the directory and workspace its
// object database belongs to. Retention and GC use it.
type SnapshotEntry struct {
	Snapshot
	Directory   string
	WorkspaceID string
}

// StagedRevertEntry is one staged revert joined with its session's directory.
type StagedRevertEntry struct {
	SessionID   string
	WorkspaceID string
	Directory   string
	Staged      StagedRevert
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
// counter, and a different Step number means the next step. An administrative
// revert_original row gets no ordinal: it exists only while a staged revert
// pins it.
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

// RecordSnapshot stores one administrative snapshot row. Step snapshots are
// projected from their events; this is for the revert_original row a staged
// revert creates.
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

// DeleteSnapshot removes one snapshot row. The tree is pruned by the snapshot
// object database's garbage collector once no retained row references it.
func (s *Store) DeleteSnapshot(ctx context.Context, id string) error {
	return s.DeleteSnapshots(ctx, []string{id})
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

// StageRevert records the pre-revert snapshot and the staged file plan in one
// transaction, before the caller restores any file.
func (s *Store) StageRevert(ctx context.Context, sessionID string, original Snapshot, staged StagedRevert) error {
	if staged.SnapshotID == "" || staged.OriginalSnapshotID == "" {
		return fmt.Errorf("state: stage revert: snapshot IDs are required")
	}
	if staged.CreatedMs == 0 {
		staged.CreatedMs = nowMs()
	}
	raw, err := json.Marshal(staged)
	if err != nil {
		return fmt.Errorf("state: encode staged revert: %w", err)
	}
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := s.readSession(ctx, w.tx, sessionID); err != nil {
			return err
		}
		original.SessionID = sessionID
		if err := insertSnapshot(ctx, w.tx, original); err != nil {
			return err
		}
		result, err := w.tx.ExecContext(ctx,
			`UPDATE sessions SET revert_json = ?, updated_ms = ? WHERE id = ?`,
			string(raw), nowMs(), sessionID)
		if err != nil {
			return fmt.Errorf("state: stage revert: %w", err)
		}
		return requireRow(result, sessionID)
	})
}

// StagedRevert returns the session's staged revert, or an error wrapping
// ErrNotFound when none is staged.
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

// CommitRevert atomically records the durable truncation, removes the staged
// state, and drops the pre-revert snapshot row. The staged revert must still be
// the one CommitRevert was built from.
func (s *Store) CommitRevert(ctx context.Context, sessionID string, staged StagedRevert, committed protocol.SessionRevertCommittedData) (Event, error) {
	raw, err := json.Marshal(committed)
	if err != nil {
		return Event{}, fmt.Errorf("state: encode session.revert.committed: %w", err)
	}
	var event Event
	err = s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if err := requireStaged(ctx, w.tx, sessionID, staged.SnapshotID); err != nil {
			return err
		}
		stored, err := w.append(ctx, sessionID, protocol.EventSessionRevertCommitted, protocol.EventVersion1, raw,
			projections[eventKey{protocol.EventSessionRevertCommitted, protocol.EventVersion1}])
		if err != nil {
			return err
		}
		if staged.OriginalSnapshotID != "" {
			if _, err := w.tx.ExecContext(ctx, `DELETE FROM snapshots WHERE id = ?`, staged.OriginalSnapshotID); err != nil {
				return fmt.Errorf("state: drop pre-revert snapshot: %w", err)
			}
		}
		// Step snapshots beyond the boundary describe work the revert removed.
		// Their rows go with it; the snapshot object database reclaims the
		// trees once no retained row references them.
		if _, err := w.tx.ExecContext(ctx,
			`DELETE FROM snapshots WHERE session_id = ? AND event_seq > ?`,
			sessionID, staged.BoundaryEventSeq); err != nil {
			return fmt.Errorf("state: drop post-boundary snapshots: %w", err)
		}
		event = stored
		return nil
	})
	if err != nil {
		return Event{}, err
	}
	return event, nil
}

// ClearRevert discards a staged revert and drops its pre-revert snapshot. The
// caller restores the original files before calling it.
func (s *Store) ClearRevert(ctx context.Context, sessionID, snapshotID string) (Event, error) {
	raw, err := json.Marshal(protocol.SessionRevertClearedData{SnapshotID: snapshotID})
	if err != nil {
		return Event{}, fmt.Errorf("state: encode session.revert.cleared: %w", err)
	}
	var event Event
	err = s.write(ctx, func(ctx context.Context, w *writeTx) error {
		staged, err := readStagedRevert(ctx, w.tx, sessionID)
		if err != nil {
			return err
		}
		if staged.SnapshotID != snapshotID {
			return fmt.Errorf("%w: a different revert is staged", ErrRevertNotStaged)
		}
		stored, err := w.append(ctx, sessionID, protocol.EventSessionRevertCleared, protocol.EventVersion1, raw,
			projections[eventKey{protocol.EventSessionRevertCleared, protocol.EventVersion1}])
		if err != nil {
			return err
		}
		if staged.OriginalSnapshotID != "" {
			if _, err := w.tx.ExecContext(ctx, `DELETE FROM snapshots WHERE id = ?`, staged.OriginalSnapshotID); err != nil {
				return fmt.Errorf("state: drop pre-revert snapshot: %w", err)
			}
		}
		event = stored
		return nil
	})
	if err != nil {
		return Event{}, err
	}
	return event, nil
}

func requireStaged(ctx context.Context, q queryRower, sessionID, snapshotID string) error {
	staged, err := readStagedRevert(ctx, q, sessionID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("%w: session %s", ErrRevertNotStaged, sessionID)
		}
		return err
	}
	if staged.SnapshotID != snapshotID {
		return fmt.Errorf("%w: a different revert is staged", ErrRevertNotStaged)
	}
	return nil
}

// SnapshotsForGC returns every snapshot with the directory and workspace whose
// object database holds its tree.
func (s *Store) SnapshotsForGC(ctx context.Context) ([]SnapshotEntry, error) {
	rows, err := s.Read.QueryContext(ctx, `
		SELECT snap.id, snap.session_id, snap.step, snap.step_ord, snap.kind, snap.tree_id,
		       snap.message_ord, snap.event_seq, snap.files_json, snap.created_ms,
		       ses.directory, ses.workspace_id
		FROM snapshots snap JOIN sessions ses ON ses.id = snap.session_id
		ORDER BY snap.session_id, snap.created_ms, snap.id`)
	if err != nil {
		return nil, fmt.Errorf("state: list snapshots for gc: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var entries []SnapshotEntry
	for rows.Next() {
		var snapshot Snapshot
		var raw string
		var entry SnapshotEntry
		if err := rows.Scan(&snapshot.ID, &snapshot.SessionID, &snapshot.Step, &snapshot.StepOrd,
			&snapshot.Kind, &snapshot.TreeID, &snapshot.MessageOrd, &snapshot.EventSeq, &raw,
			&snapshot.CreatedMs, &entry.Directory, &entry.WorkspaceID); err != nil {
			return nil, fmt.Errorf("state: read snapshot for gc: %w", err)
		}
		if err := json.Unmarshal([]byte(raw), &snapshot.Files); err != nil {
			return nil, fmt.Errorf("state: decode snapshot files: %w", err)
		}
		entry.Snapshot = snapshot
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list snapshots for gc: %w", err)
	}
	return entries, nil
}

// DeleteSnapshots removes snapshot rows by ID in one transaction.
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

// StagedReverts returns every staged revert with its directory, so startup can
// finish an interrupted stage and GC can pin its snapshots.
func (s *Store) StagedReverts(ctx context.Context) ([]StagedRevertEntry, error) {
	rows, err := s.Read.QueryContext(ctx, `
		SELECT id, workspace_id, directory, revert_json FROM sessions
		WHERE revert_json IS NOT NULL ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("state: list staged reverts: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var entries []StagedRevertEntry
	for rows.Next() {
		var entry StagedRevertEntry
		var raw string
		if err := rows.Scan(&entry.SessionID, &entry.WorkspaceID, &entry.Directory, &raw); err != nil {
			return nil, fmt.Errorf("state: read staged revert: %w", err)
		}
		if err := json.Unmarshal([]byte(raw), &entry.Staged); err != nil {
			return nil, fmt.Errorf("state: decode staged revert: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list staged reverts: %w", err)
	}
	return entries, nil
}

// ActiveDescendantsCreatedAfter returns the sessions below sessionID that were
// created after afterMs and still have work: a running execution or an
// unconsumed inbox item. A revert refuses while any exists, because its plan
// cannot cover work that started later.
func (s *Store) ActiveDescendantsCreatedAfter(ctx context.Context, sessionID string, afterMs int64) ([]string, error) {
	rows, err := s.Read.QueryContext(ctx, `
		WITH RECURSIVE tree(id) AS (
			SELECT id FROM sessions WHERE parent_id = ?
			UNION ALL
			SELECT child.id FROM sessions child JOIN tree ON child.parent_id = tree.id
		)
		SELECT t.id FROM tree t JOIN sessions s ON s.id = t.id
		WHERE s.created_ms > ?
		  AND (s.status = 'busy' OR EXISTS (
			SELECT 1 FROM inbox_items item
			WHERE item.session_id = s.id AND item.state != 'consumed'
		  ))
		ORDER BY t.id`, sessionID, afterMs)
	if err != nil {
		return nil, fmt.Errorf("state: list active descendants: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("state: read active descendant: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list active descendants: %w", err)
	}
	return ids, nil
}
