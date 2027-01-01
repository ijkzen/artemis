package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
)

// Projection maintenance modes.
const (
	// ProjectionModeCheck replays the log into a shadow projection and reports
	// drift without writing to the live database.
	ProjectionModeCheck = "check"
	// ProjectionModeRebuild replays into a shadow projection and replaces the
	// drifted live rows from it.
	ProjectionModeRebuild = "rebuild"
)

// Drift kinds reported by a projection check.
const (
	// ProjectionDriftMissing is a rebuilt row the live projection lacks.
	ProjectionDriftMissing = "missing"
	// ProjectionDriftUnexpected is a live row the log does not rebuild.
	ProjectionDriftUnexpected = "unexpected"
	// ProjectionDriftChanged is a field whose live and rebuilt values differ.
	ProjectionDriftChanged = "changed"
)

// Reasons a session was not rebuilt.
const (
	// ProjectionSkipBusy is an active execution: rebuilding it would race the
	// runtime, so the session is left untouched.
	ProjectionSkipBusy = "session_busy"
	// ProjectionSkipStale is a session whose log advanced between the replay
	// and the repair; a later run can retry it.
	ProjectionSkipStale = "stale"
)

// ErrInvalidProjectionTarget reports a target that names neither or both of a
// session and all sessions.
var ErrInvalidProjectionTarget = errors.New("state: projection target must name one session or all sessions")

// ErrProjectionStale reports that a session's log advanced while its
// projections were being rebuilt. Nothing is written for that session.
var ErrProjectionStale = errors.New("state: session changed during projection rebuild")

// ProjectionTarget selects the sessions a check or rebuild covers.
type ProjectionTarget struct {
	// SessionID names one session. It is exclusive with All.
	SessionID string
	// All selects every session in the database.
	All bool
}

func (t ProjectionTarget) validate() error {
	if (t.SessionID == "") == !t.All {
		return ErrInvalidProjectionTarget
	}
	return nil
}

// ProjectionDrift is one disagreement between the live projection and a
// replay of the durable log. Field is empty for a whole-row difference.
type ProjectionDrift struct {
	SessionID    string `json:"sessionID"`
	Table        string `json:"table"`
	Key          string `json:"key"`
	Field        string `json:"field,omitempty"`
	Kind         string `json:"kind"`
	LiveValue    string `json:"liveValue,omitempty"`
	RebuiltValue string `json:"rebuiltValue,omitempty"`
}

// ProjectionSkip is a session a rebuild deliberately left untouched.
type ProjectionSkip struct {
	SessionID string `json:"sessionID"`
	Reason    string `json:"reason"`
}

// ProjectionFailure is a session whose log could not be replayed.
type ProjectionFailure struct {
	SessionID string `json:"sessionID"`
	Error     string `json:"error"`
}

// ProjectionReport is the structured result of a check or rebuild. Drift lists
// what the replay found; Clean is true when no drift remains after the
// operation, so a successful rebuild is clean while still naming what it
// repaired.
type ProjectionReport struct {
	Mode     string              `json:"mode"`
	Sessions int                 `json:"sessions"`
	Drift    []ProjectionDrift   `json:"drift"`
	Repaired int                 `json:"repaired"`
	Skipped  []ProjectionSkip    `json:"skipped,omitempty"`
	Failures []ProjectionFailure `json:"failures,omitempty"`
	Clean    bool                `json:"clean"`
}

// projectionPageSize bounds one page of events read for replay.
const projectionPageSize = 1000

// projectionTable describes one table that is derived only from the event
// log. Administrative tables (workspaces, worktrees, attachments, imports,
// saved rules) are not replayed; attachment rows are seeded into the shadow so
// the message references can be projected.
type projectionTable struct {
	name  string
	query string
	key   []string
}

var projectionTables = []projectionTable{
	{
		name: "sessions",
		// updated_ms is intentionally absent: administrative row updates
		// change it outside the log, so it is not a pure function of the log.
		// Repair preserves the live value, as it does legacy revert_json.
		query: `SELECT id, workspace_id, parent_id, directory, title, agent_id, depth,
		               status, next_event_seq, created_ms, model, model_override,
		               inbox_paused, inbox_pause_reason
		        FROM sessions WHERE id = ?`,
		key: []string{"id"},
	},
	{
		name: "messages",
		query: `SELECT id, session_id, role, text, status, step, input_tokens,
		               output_tokens, reasoning_tokens, cache_read_tokens,
		               cache_write_tokens, usage_reported, total_tokens,
		               non_cached_input_tokens, cost_usd, usage_source, provider_id,
		               model_id, variant, reasoning_json, created_ms, updated_ms
		        FROM messages WHERE session_id = ?`,
		key: []string{"id"},
	},
	{
		name: "session_worktree_markers",
		query: `SELECT session_id, seq, worktree_path, sha, ref, output, copied_files, created_ms
		        FROM session_worktree_markers WHERE session_id = ?`,
		key: []string{"session_id", "seq"},
	},
	{
		name: "inbox_items",
		query: `SELECT id, session_id, message_id, delivery, state, execution_id,
		               ord, created_ms
		        FROM inbox_items WHERE session_id = ?`,
		key: []string{"id"},
	},
	{
		name: "executions",
		query: `SELECT id, session_id, status, reason, code, message, started_ms, ended_ms
		        FROM executions WHERE session_id = ?`,
		key: []string{"id"},
	},
	{
		name: "todos",
		query: `SELECT id, session_id, position, content, status, updated_ms
		        FROM todos WHERE session_id = ?`,
		key: []string{"id"},
	},
	{
		name: "compactions",
		query: `SELECT id, session_id, agent, trigger, status, summary, recent, model, mode,
		               input_id, error_code, error_message, usage_json, start_seq, through_seq,
		               first_kept_message_id, summarized_through_message_id,
		               before_tokens, after_tokens, created_ms, completed_ms
		        FROM compactions WHERE session_id = ?`,
		key: []string{"id"},
	},
	{
		name: "snapshots",
		query: `SELECT id, session_id, step, step_ord, kind, tree_id, message_ord,
		               event_seq, files_json, created_ms
		        FROM snapshots WHERE session_id = ?`,
		key: []string{"id"},
	},
	{
		name: "session_skills",
		query: `SELECT session_id, skill_id, event_seq, activated_ms
		        FROM session_skills WHERE session_id = ?`,
		key: []string{"skill_id"},
	},
	{
		// Tool-result references are administrative: a tool creates them while
		// it runs, before the terminal event is durable. Only the message
		// references are a pure projection of message.created.
		name: "attachment_refs",
		query: `SELECT ar.attachment_id, ar.ref_type, ar.ref_id, ar.ord, ar.created_ms
		        FROM attachment_refs ar JOIN attachments a ON a.id = ar.attachment_id
		        WHERE a.session_id = ? AND ar.ref_type = 'message'`,
		key: []string{"attachment_id", "ref_type", "ref_id"},
	},
}

// projectionRowSet is one table's rows keyed by their primary key. Values keep
// their SQL types so they can be written back unchanged.
type projectionRowSet struct {
	columns []string
	rows    map[string]map[string]any
	order   []string
}

// CheckProjections replays the selected sessions' logs into a shadow projection
// and reports drift. It never writes to the live database.
func (s *Store) CheckProjections(ctx context.Context, target ProjectionTarget) (ProjectionReport, error) {
	return s.maintainProjections(ctx, target, false)
}

// RebuildProjections replays the selected sessions' logs into a shadow
// projection and repairs the live rows that disagree with it. A session with
// an active execution is skipped, and a session whose log advanced during the
// replay is left for a later run, so a live session is never disturbed.
func (s *Store) RebuildProjections(ctx context.Context, target ProjectionTarget) (ProjectionReport, error) {
	return s.maintainProjections(ctx, target, true)
}

func (s *Store) maintainProjections(ctx context.Context, target ProjectionTarget, rebuild bool) (ProjectionReport, error) {
	mode := ProjectionModeCheck
	if rebuild {
		mode = ProjectionModeRebuild
	}
	report := ProjectionReport{Mode: mode, Drift: []ProjectionDrift{}}
	if err := target.validate(); err != nil {
		return report, err
	}

	// One read transaction gives the log and live projections a consistent
	// snapshot, even while the server appends events.
	tx, err := s.Read.BeginTx(ctx, nil)
	if err != nil {
		return report, fmt.Errorf("state: begin projection read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	sessions, err := readProjectionSessions(ctx, tx, target)
	if err != nil {
		return report, err
	}
	report.Sessions = len(sessions)

	shadow, err := openShadow(ctx)
	if err != nil {
		return report, err
	}
	defer func() { _ = shadow.Close() }()

	if err := seedShadow(ctx, shadow, tx, sessions); err != nil {
		return report, err
	}

	for _, session := range sessions {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		watermark, err := replayShadowSession(ctx, shadow, tx, session.ID)
		if err != nil {
			report.Failures = append(report.Failures, ProjectionFailure{
				SessionID: session.ID, Error: err.Error(),
			})
			continue
		}
		live, err := loadProjectionRows(ctx, tx, session.ID)
		if err != nil {
			report.Failures = append(report.Failures, ProjectionFailure{
				SessionID: session.ID, Error: err.Error(),
			})
			continue
		}
		rebuilt, err := loadProjectionRows(ctx, shadow, session.ID)
		if err != nil {
			report.Failures = append(report.Failures, ProjectionFailure{
				SessionID: session.ID, Error: err.Error(),
			})
			continue
		}
		drift := diffProjections(session.ID, live, rebuilt)
		report.Drift = append(report.Drift, drift...)
		if !rebuild || len(drift) == 0 {
			continue
		}
		err = s.repairProjection(ctx, session.ID, watermark, rebuilt)
		switch {
		case err == nil:
			report.Repaired++
		case errors.Is(err, ErrSessionBusy):
			report.Skipped = append(report.Skipped, ProjectionSkip{SessionID: session.ID, Reason: ProjectionSkipBusy})
		case errors.Is(err, ErrProjectionStale), errors.Is(err, ErrNotFound):
			report.Skipped = append(report.Skipped, ProjectionSkip{SessionID: session.ID, Reason: ProjectionSkipStale})
		default:
			report.Failures = append(report.Failures, ProjectionFailure{
				SessionID: session.ID, Error: err.Error(),
			})
		}
	}

	sortProjectionReport(&report)
	report.Clean = len(report.Drift) == 0 && len(report.Failures) == 0
	if rebuild {
		report.Clean = len(report.Failures) == 0 && len(report.Skipped) == 0
	}
	return report, nil
}

// readProjectionSessions selects the sessions one maintenance call covers.
func readProjectionSessions(ctx context.Context, tx *sql.Tx, target ProjectionTarget) ([]Session, error) {
	if target.SessionID != "" {
		session, err := readSessionTx(ctx, tx, target.SessionID)
		if err != nil {
			return nil, err
		}
		return []Session{*session}, nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, workspace_id, parent_id, directory, title, agent_id, depth,
		       status, created_ms, updated_ms, model, model_override
		FROM sessions ORDER BY created_ms, id`)
	if err != nil {
		return nil, fmt.Errorf("state: list sessions for projection maintenance: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var sessions []Session
	for rows.Next() {
		var session Session
		var parentID sql.NullString
		if err := rows.Scan(&session.ID, &session.WorkspaceID, &parentID,
			&session.Directory, &session.Title, &session.AgentID, &session.Depth,
			&session.Status, &session.CreatedMs, &session.UpdatedMs, &session.Model, &session.ModelOverride); err != nil {
			return nil, fmt.Errorf("state: read session for projection maintenance: %w", err)
		}
		session.ParentID = parentID.String
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list sessions for projection maintenance: %w", err)
	}
	return sessions, nil
}

// openShadow opens an empty in-memory database with the current schema. The
// shadow is never used for anything the live store can observe.
func openShadow(ctx context.Context) (*sql.DB, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, fmt.Errorf("state: open shadow projection: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("state: configure shadow projection: %w", err)
	}
	if _, err := migrate(ctx, db, migrationsFS(), ""); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("state: migrate shadow projection: %w", err)
	}
	// The attachment rebuilds end with foreign keys re-enabled, but the
	// shadow seeds attachment rows before their sessions are replayed, so its
	// own switch decides.
	if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("state: configure shadow projection: %w", err)
	}
	return db, nil
}

// seedShadow copies the administrative rows a replay needs: the workspaces
// for foreign-key context and each selected session's attachment rows, because
// message.created projects attachment references against them.
func seedShadow(ctx context.Context, shadow *sql.DB, src *sql.Tx, sessions []Session) error {
	tx, err := shadow.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("state: begin shadow seed: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := src.QueryContext(ctx, `SELECT id, root, name, name_custom, revision, created_ms FROM workspaces`)
	if err != nil {
		return fmt.Errorf("state: read workspaces for shadow: %w", err)
	}
	for rows.Next() {
		var id, root, name string
		var customName bool
		var revision, createdMs int64
		if err := rows.Scan(&id, &root, &name, &customName, &revision, &createdMs); err != nil {
			_ = rows.Close()
			return fmt.Errorf("state: read workspace for shadow: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO workspaces (id, root, name, name_custom, revision, created_ms) VALUES (?, ?, ?, ?, ?, ?)`,
			id, root, name, customName, revision, createdMs); err != nil {
			_ = rows.Close()
			return fmt.Errorf("state: seed shadow workspace: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("state: read workspaces for shadow: %w", err)
	}
	_ = rows.Close()

	for _, session := range sessions {
		attachments, err := listAttachments(ctx, src, session.ID)
		if err != nil {
			return err
		}
		for _, attachment := range attachments {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO attachments (id, session_id, workspace_id, filename, mime, size,
				                         sha256, kind, width, height, created_ms)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				attachment.ID, attachment.SessionID, attachment.WorkspaceID, attachment.Filename,
				attachment.MIME, attachment.Size, attachment.SHA256, attachment.Kind,
				attachment.Width, attachment.Height, attachment.CreatedMs); err != nil {
				return fmt.Errorf("state: seed shadow attachment: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("state: commit shadow seed: %w", err)
	}
	return nil
}

// replayShadowSession applies one session's durable log to the shadow and
// returns the last sequence it replayed.
func replayShadowSession(ctx context.Context, shadow *sql.DB, src *sql.Tx, sessionID string) (int64, error) {
	tx, err := shadow.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("state: begin shadow replay: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var watermark int64
	after := int64(0)
	for {
		events, err := readEventPage(ctx, src, sessionID, after)
		if err != nil {
			return 0, err
		}
		for _, event := range events {
			p, ok := projections[eventKey{event.Type, event.Version}]
			if !ok {
				return 0, fmt.Errorf("%w: session %s carries %s version %d",
					ErrUnknownEvent, sessionID, event.Type, event.Version)
			}
			appended, err := appendEvent(ctx, tx, event.ID, sessionID, event.Type, event.Version,
				event.Data, p, event.CreatedMs)
			if err != nil {
				return 0, fmt.Errorf("state: replay %s: %w", sessionID, err)
			}
			if appended.Seq != event.Seq {
				return 0, fmt.Errorf("state: session %s log is not contiguous: replayed %d for sequence %d",
					sessionID, appended.Seq, event.Seq)
			}
			after = event.Seq
			watermark = event.Seq
		}
		if len(events) < projectionPageSize {
			break
		}
	}
	if watermark == 0 {
		return 0, fmt.Errorf("%w: session %s has no durable events", ErrNotFound, sessionID)
	}
	// Counters never rewind in the live database; the shadow must end at the
	// same next sequence.
	if _, err := tx.ExecContext(ctx,
		`UPDATE sessions SET next_event_seq = ? WHERE id = ?`, watermark+1, sessionID); err != nil {
		return 0, fmt.Errorf("state: set shadow next sequence: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("state: commit shadow replay: %w", err)
	}
	return watermark, nil
}

// readEventPage reads one page of a session's log through q.
func readEventPage(ctx context.Context, q queryContexter, sessionID string, after int64) ([]Event, error) {
	rows, err := q.QueryContext(ctx, readEvents, sessionID, after, math.MaxInt64, projectionPageSize)
	if err != nil {
		return nil, fmt.Errorf("state: read projection events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var events []Event
	for rows.Next() {
		var event Event
		var data string
		if err := rows.Scan(&event.ID, &event.Seq, &event.Type, &event.Version,
			&event.CreatedMs, &data, &event.WorkspaceID); err != nil {
			return nil, fmt.Errorf("state: read projection event: %w", err)
		}
		event.SessionID = sessionID
		event.Data = []byte(data)
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read projection events: %w", err)
	}
	return events, nil
}

// loadProjectionRows reads every projection table for one session through q.
func loadProjectionRows(ctx context.Context, q queryContexter, sessionID string) (map[string]projectionRowSet, error) {
	out := make(map[string]projectionRowSet, len(projectionTables))
	for _, table := range projectionTables {
		rows, err := loadProjectionTable(ctx, q, table, sessionID)
		if err != nil {
			return nil, err
		}
		out[table.name] = rows
	}
	return out, nil
}

func loadProjectionTable(ctx context.Context, q queryContexter, table projectionTable, sessionID string) (projectionRowSet, error) {
	rows, err := q.QueryContext(ctx, table.query, sessionID)
	if err != nil {
		return projectionRowSet{}, fmt.Errorf("state: read %s projection: %w", table.name, err)
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		return projectionRowSet{}, fmt.Errorf("state: read %s columns: %w", table.name, err)
	}
	set := projectionRowSet{columns: columns, rows: map[string]map[string]any{}}
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return projectionRowSet{}, fmt.Errorf("state: read %s row: %w", table.name, err)
		}
		row := make(map[string]any, len(columns))
		for i, column := range columns {
			row[column] = values[i]
		}
		key := projectionKey(table, row)
		set.rows[key] = row
		set.order = append(set.order, key)
	}
	if err := rows.Err(); err != nil {
		return projectionRowSet{}, fmt.Errorf("state: read %s projection: %w", table.name, err)
	}
	sort.Strings(set.order)
	return set, nil
}

func projectionKey(table projectionTable, row map[string]any) string {
	parts := make([]string, len(table.key))
	for i, column := range table.key {
		parts[i] = displaySQLValue(row[column])
	}
	return strings.Join(parts, "\x1f")
}

// diffProjections compares the live and rebuilt row sets. Snapshot rows are
// never deleted by retention (ADR-0021); a step snapshot row still absent from
// live storage was removed outside the event log, so a rebuilt-only row is not
// resurrected. A live revert_original snapshot is administrative and has no
// event behind it. Every other difference is named exactly.
func diffProjections(sessionID string, live, rebuilt map[string]projectionRowSet) []ProjectionDrift {
	var drift []ProjectionDrift
	for _, table := range projectionTables {
		liveSet, rebuiltSet := live[table.name], rebuilt[table.name]
		keys := map[string]bool{}
		for key := range liveSet.rows {
			keys[key] = true
		}
		for key := range rebuiltSet.rows {
			keys[key] = true
		}
		sorted := make([]string, 0, len(keys))
		for key := range keys {
			sorted = append(sorted, key)
		}
		sort.Strings(sorted)
		for _, key := range sorted {
			liveRow, liveOK := liveSet.rows[key]
			rebuiltRow, rebuiltOK := rebuiltSet.rows[key]
			switch {
			case liveOK && !rebuiltOK:
				if table.name == "snapshots" && displaySQLValue(liveRow["kind"]) == SnapshotKindRevertOriginal {
					continue
				}
				drift = append(drift, ProjectionDrift{
					SessionID: sessionID, Table: table.name, Key: key,
					Kind: ProjectionDriftUnexpected, LiveValue: summarizeRow(liveRow),
				})
			case !liveOK && rebuiltOK:
				if table.name == "snapshots" {
					// A snapshot row deleted outside the log stays deleted;
					// replaying must not resurrect it.
					continue
				}
				drift = append(drift, ProjectionDrift{
					SessionID: sessionID, Table: table.name, Key: key,
					Kind: ProjectionDriftMissing, RebuiltValue: summarizeRow(rebuiltRow),
				})
			default:
				for _, column := range liveSet.columns {
					liveValue, rebuiltValue := liveRow[column], rebuiltRow[column]
					if sqlValuesEqual(liveValue, rebuiltValue) {
						continue
					}
					drift = append(drift, ProjectionDrift{
						SessionID: sessionID, Table: table.name, Key: key, Field: column,
						Kind:      ProjectionDriftChanged,
						LiveValue: displaySQLValue(liveValue), RebuiltValue: displaySQLValue(rebuiltValue),
					})
				}
			}
		}
	}
	return drift
}

// repairProjection replaces one session's projected rows from the shadow. It
// verifies inside the write transaction that the session is still idle and its
// log has not advanced, so a replay computed before the lock cannot overwrite
// newer state.
func (s *Store) repairProjection(ctx context.Context, sessionID string, watermark int64, rebuilt map[string]projectionRowSet) error {
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		var status string
		err := w.tx.QueryRowContext(ctx,
			`SELECT status FROM sessions WHERE id = ?`, sessionID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s", ErrNotFound, sessionID)
		}
		if err != nil {
			return fmt.Errorf("state: read session for projection repair: %w", err)
		}
		if status == StatusBusy {
			return fmt.Errorf("%w: %s", ErrSessionBusy, sessionID)
		}
		var current int64
		if err := w.tx.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(seq), 0) FROM events WHERE session_id = ?`, sessionID,
		).Scan(&current); err != nil {
			return fmt.Errorf("state: read session watermark for projection repair: %w", err)
		}
		if current != watermark {
			return fmt.Errorf("%w: session %s at %d, replayed %d",
				ErrProjectionStale, sessionID, current, watermark)
		}

		if err := updateSessionProjection(ctx, w.tx, sessionID, rebuilt["sessions"]); err != nil {
			return err
		}
		for _, table := range []string{"inbox_items", "messages", "executions",
			"todos", "compactions", "session_skills"} {
			if _, err := w.tx.ExecContext(ctx,
				`DELETE FROM `+table+` WHERE session_id = ?`, sessionID); err != nil {
				return fmt.Errorf("state: clear %s projection: %w", table, err)
			}
		}
		if _, err := w.tx.ExecContext(ctx, `
			DELETE FROM attachment_refs
			WHERE ref_type = 'message'
			  AND attachment_id IN (SELECT id FROM attachments WHERE session_id = ?)`,
			sessionID); err != nil {
			return fmt.Errorf("state: clear attachment references: %w", err)
		}
		if err := updateSnapshotProjections(ctx, w.tx, rebuilt["snapshots"]); err != nil {
			return err
		}
		if err := deleteUnexpectedSnapshots(ctx, w.tx, sessionID, rebuilt["snapshots"]); err != nil {
			return err
		}
		for _, name := range []string{"messages", "inbox_items", "executions",
			"todos", "compactions", "session_skills", "attachment_refs"} {
			if err := insertProjectionRows(ctx, w.tx, name, rebuilt[name]); err != nil {
				return err
			}
		}
		return nil
	})
}

// updateSessionProjection rewrites the projected columns of the session row.
// Administrative columns (revert_json) are preserved.
func updateSessionProjection(ctx context.Context, tx *sql.Tx, sessionID string, set projectionRowSet) error {
	rows := set.rows
	if len(rows) != 1 {
		return fmt.Errorf("%w: session %s projected %d rows", ErrProjectionStale, sessionID, len(rows))
	}
	var row map[string]any
	for _, value := range rows {
		row = value
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE sessions SET workspace_id = ?, parent_id = ?, directory = ?, title = ?,
		                    agent_id = ?, depth = ?, status = ?, next_event_seq = ?,
		                    created_ms = ?, model = ?, model_override = ?,
		                    inbox_paused = ?, inbox_pause_reason = ?
		WHERE id = ?`,
		row["workspace_id"], row["parent_id"], row["directory"], row["title"],
		row["agent_id"], row["depth"], row["status"], row["next_event_seq"],
		row["created_ms"], row["model"], row["model_override"],
		row["inbox_paused"], row["inbox_pause_reason"], sessionID)
	if err != nil {
		return fmt.Errorf("state: update session projection: %w", err)
	}
	if err := requireRow(result, sessionID); err != nil {
		return fmt.Errorf("%w: %s", ErrProjectionStale, sessionID)
	}
	return nil
}

// updateSnapshotProjections updates the snapshot rows the log still describes
// and that exist live. A row absent from live storage is not recreated; a live
// revert_original row has no event and is left alone.
func updateSnapshotProjections(ctx context.Context, tx *sql.Tx, set projectionRowSet) error {
	for _, key := range set.order {
		row := set.rows[key]
		if _, err := tx.ExecContext(ctx, `
			UPDATE snapshots SET session_id = ?, step = ?, step_ord = ?, kind = ?,
			                     tree_id = ?, message_ord = ?, event_seq = ?,
			                     files_json = ?, created_ms = ?
			WHERE id = ?`,
			row["session_id"], row["step"], row["step_ord"], row["kind"],
			row["tree_id"], row["message_ord"], row["event_seq"],
			row["files_json"], row["created_ms"], row["id"]); err != nil {
			return fmt.Errorf("state: update snapshot projection: %w", err)
		}
	}
	return nil
}

// deleteUnexpectedSnapshots removes step rows the log does not describe. A
// rebuilt-only row is left absent (it was deleted outside the log); a live
// revert_original row is administrative and has no event behind it, so both
// survive. A live step row with no rebuilt twin is drift and must go, or the
// rebuild would report a repair it did not make.
func deleteUnexpectedSnapshots(ctx context.Context, tx *sql.Tx, sessionID string, rebuilt projectionRowSet) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT id, kind FROM snapshots WHERE session_id = ?`, sessionID)
	if err != nil {
		return fmt.Errorf("state: read snapshots for repair: %w", err)
	}
	var stale []string
	for rows.Next() {
		var id, kind string
		if err := rows.Scan(&id, &kind); err != nil {
			_ = rows.Close()
			return fmt.Errorf("state: read snapshot for repair: %w", err)
		}
		if kind == SnapshotKindRevertOriginal {
			continue
		}
		if _, ok := rebuilt.rows[id]; ok {
			continue
		}
		stale = append(stale, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("state: read snapshots for repair: %w", err)
	}
	_ = rows.Close()
	for _, id := range stale {
		if _, err := tx.ExecContext(ctx, `DELETE FROM snapshots WHERE id = ?`, id); err != nil {
			return fmt.Errorf("state: delete unexpected snapshot: %w", err)
		}
	}
	return nil
}

// insertProjectionRows inserts one table's rebuilt rows in primary-key order.
func insertProjectionRows(ctx context.Context, tx *sql.Tx, name string, set projectionRowSet) error {
	if len(set.rows) == 0 {
		return nil
	}
	table, ok := projectionTableByName(name)
	if !ok {
		return fmt.Errorf("state: unknown projection table %s", name)
	}
	placeholders := make([]string, len(set.columns))
	for i := range placeholders {
		placeholders[i] = "?"
	}
	query := `INSERT INTO ` + table.name + ` (` + strings.Join(set.columns, ", ") +
		`) VALUES (` + strings.Join(placeholders, ", ") + `)`
	for _, key := range set.order {
		row := set.rows[key]
		values := make([]any, len(set.columns))
		for i, column := range set.columns {
			values[i] = row[column]
		}
		if _, err := tx.ExecContext(ctx, query, values...); err != nil {
			return fmt.Errorf("state: insert %s projection: %w", name, err)
		}
	}
	return nil
}

func projectionTableByName(name string) (projectionTable, bool) {
	for _, table := range projectionTables {
		if table.name == name {
			return table, true
		}
	}
	return projectionTable{}, false
}

// displaySQLValue renders a scanned SQL value for a report.
func displaySQLValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return "NULL"
	case []byte:
		return string(typed)
	default:
		return fmt.Sprint(typed)
	}
}

func sqlValuesEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return fmt.Sprintf("%T\x1f%v", a, a) == fmt.Sprintf("%T\x1f%v", b, b)
}

func summarizeRow(row map[string]any) string {
	parts := make([]string, 0, len(row))
	names := make([]string, 0, len(row))
	for name := range row {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		parts = append(parts, name+"="+displaySQLValue(row[name]))
	}
	return strings.Join(parts, ", ")
}

func sortProjectionReport(report *ProjectionReport) {
	sort.SliceStable(report.Drift, func(i, j int) bool {
		a, b := report.Drift[i], report.Drift[j]
		if a.SessionID != b.SessionID {
			return a.SessionID < b.SessionID
		}
		if a.Table != b.Table {
			return a.Table < b.Table
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.Field < b.Field
	})
	sort.SliceStable(report.Skipped, func(i, j int) bool {
		return report.Skipped[i].SessionID < report.Skipped[j].SessionID
	})
	sort.SliceStable(report.Failures, func(i, j int) bool {
		return report.Failures[i].SessionID < report.Failures[j].SessionID
	})
}
