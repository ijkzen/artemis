package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// Event is one durable session event. Seq is monotonic per session and is
// never reused. Data is the JSON payload. An event whose session still exists
// carries that session's WorkspaceID.
type Event struct {
	ID          string
	SessionID   string
	WorkspaceID string
	Seq         int64
	Type        string
	Version     int64
	CreatedMs   int64
	Data        []byte
}

// projection applies one event shape to the queryable state inside the write
// transaction. Keyed by (type, version): a new shape gets a new version and
// keeps the old handler so historical events still replay.
type projection struct {
	// origin marks an event that creates its session. Its projection runs
	// before the event row is written, and it is sequenced at 1 because no
	// session row exists yet to allocate from.
	origin bool
	apply  func(ctx context.Context, tx *sql.Tx, e *Event) error
}

type eventKey struct {
	typ     string
	version int64
}

var projections = map[eventKey]projection{
	{protocol.EventSessionCreated, protocol.EventVersion1}:      {origin: true, apply: projectSessionCreated},
	{protocol.EventSessionRenamed, protocol.EventVersion1}:      {apply: projectSessionRenamed},
	{protocol.EventSessionModelChanged, protocol.EventVersion1}: {apply: projectSessionModelChanged},
	{protocol.EventSessionAgentChanged, protocol.EventVersion1}: {apply: projectSessionAgentChanged},
	{protocol.EventSessionDeleted, protocol.EventVersion1}:      {apply: projectSessionDeleted},
}

func init() {
	for key, p := range conversationProjections {
		projections[key] = p
	}
}

// Append records one durable event for a session and applies its projection
// in the same immediate transaction, then publishes it to subscribers. A
// projection failure rolls back both. It returns the stored event.
func (s *Store) Append(ctx context.Context, sessionID, eventType string, version int64, data []byte) (Event, error) {
	events, err := s.AppendBatch(ctx, sessionID, EventInput{Type: eventType, Version: version, Data: data})
	if err != nil {
		return Event{}, err
	}
	return events[0], nil
}

// append sequences and records one event at the current time, applies its
// projection, and queues the event for publication after the transaction
// commits.
func (w *writeTx) append(ctx context.Context, sessionID, eventType string, version int64, data []byte, p projection) (Event, error) {
	return w.appendAt(ctx, sessionID, eventType, version, data, p, nowMs())
}

// appendAt records one event at createdMs instead of the current time. A fork
// copy uses it to keep the source event's timestamp, which message ordering and
// historical boundary projections depend on.
func (w *writeTx) appendAt(ctx context.Context, sessionID, eventType string, version int64, data []byte, p projection, createdMs int64) (Event, error) {
	event, err := appendEvent(ctx, w.tx, "", sessionID, eventType, version, data, p, createdMs)
	if err != nil {
		return Event{}, err
	}
	w.pending = append(w.pending, event)
	return event, nil
}

func appendEvent(ctx context.Context, tx *sql.Tx, id, sessionID, eventType string, version int64, data []byte, p projection, createdMs int64) (Event, error) {
	if id == "" {
		id = protocol.NewID(protocol.PrefixEvent)
	}
	event := Event{
		ID:        id,
		SessionID: sessionID,
		Type:      eventType,
		Version:   version,
		CreatedMs: createdMs,
		Data:      data,
	}

	if p.origin {
		// The event row references its session, so an origin event creates
		// the session first. It is always the session's sequence 1.
		event.Seq = 1
		if err := p.apply(ctx, tx, &event); err != nil {
			return Event{}, fmt.Errorf("state: project %s: %w", eventType, err)
		}
	} else {
		// Read the routing attribute before applying: a deletion removes the
		// row that holds it.
		err := tx.QueryRowContext(ctx,
			`SELECT workspace_id FROM sessions WHERE id = ?`, sessionID,
		).Scan(&event.WorkspaceID)
		if errors.Is(err, sql.ErrNoRows) {
			return Event{}, fmt.Errorf("%w: session %s", ErrNotFound, sessionID)
		}
		if err != nil {
			return Event{}, fmt.Errorf("state: read session for event: %w", err)
		}
		err = tx.QueryRowContext(ctx, `
			UPDATE sessions SET next_event_seq = next_event_seq + 1
			WHERE id = ? RETURNING next_event_seq - 1`, sessionID,
		).Scan(&event.Seq)
		if err != nil {
			return Event{}, fmt.Errorf("state: allocate event sequence: %w", err)
		}
	}

	_, err := tx.ExecContext(ctx, `
		INSERT INTO events (id, session_id, seq, type, version, created_ms, data_json)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		event.ID, event.SessionID, event.Seq, event.Type, event.Version, event.CreatedMs, string(event.Data))
	if err != nil {
		return Event{}, fmt.Errorf("state: append %s: %w", eventType, err)
	}
	if !p.origin {
		if err := p.apply(ctx, tx, &event); err != nil {
			return Event{}, fmt.Errorf("state: project %s: %w", eventType, err)
		}
	}
	return event, nil
}

func projectSessionCreated(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	created := data.(*protocol.SessionCreatedData)
	agentID := created.AgentID
	if agentID == "" {
		agentID = protocol.DefaultAgentID
	}
	e.WorkspaceID = created.WorkspaceID
	_, err = tx.ExecContext(ctx, `
		INSERT INTO sessions (id, workspace_id, parent_id, directory, title, agent_id, depth,
		                      status, next_event_seq, created_ms, updated_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.SessionID, created.WorkspaceID, nullString(created.ParentID), created.Directory,
		created.Title, agentID, created.Depth, StatusIdle, e.Seq+1, e.CreatedMs, e.CreatedMs)
	if err != nil {
		return fmt.Errorf("create session row: %w", err)
	}
	return nil
}

func projectSessionRenamed(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx,
		`UPDATE sessions SET title = ?, updated_ms = ? WHERE id = ?`,
		data.(*protocol.SessionRenamedData).Title, e.CreatedMs, e.SessionID,
	)
	if err != nil {
		return err
	}
	return requireRow(result, e.SessionID)
}

func projectSessionModelChanged(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	changed := data.(*protocol.SessionModelChangedData)
	result, err := tx.ExecContext(ctx,
		`UPDATE sessions SET model = ?, model_override = ?, updated_ms = ? WHERE id = ?`,
		changed.Model, boolInt(changed.Override), e.CreatedMs, e.SessionID,
	)
	if err != nil {
		return err
	}
	return requireRow(result, e.SessionID)
}

func projectSessionAgentChanged(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	changed := data.(*protocol.SessionAgentChangedData)
	result, err := tx.ExecContext(ctx,
		`UPDATE sessions SET agent_id = ?, updated_ms = ? WHERE id = ?`,
		changed.Agent, e.CreatedMs, e.SessionID,
	)
	if err != nil {
		return err
	}
	return requireRow(result, e.SessionID)
}

func boolInt(value bool) int64 {
	if value {
		return 1
	}
	return 0
}

func projectSessionDeleted(ctx context.Context, tx *sql.Tx, e *Event) error {
	// The foreign key cascades over the session's events and projections.
	result, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, e.SessionID)
	if err != nil {
		return err
	}
	return requireRow(result, e.SessionID)
}

// requireRow converts a write that matched nothing into ErrNotFound.
func requireRow(result sql.Result, id string) error {
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return nil
}

// readEvents is one page of a session's durable log, in sequence order. The
// join carries the session's workspace on every event.
const readEvents = `
	SELECT e.id, e.seq, e.type, e.version, e.created_ms, e.data_json, s.workspace_id
	FROM events e JOIN sessions s ON s.id = e.session_id
	WHERE e.session_id = ? AND e.seq > ? AND e.seq <= ?
	ORDER BY e.seq LIMIT ?`

// ReadEvents returns up to limit of the session's durable events after seq
// after and up to seq upto, in sequence order. Each event carries its
// session's workspace. limit must be positive: a caller reading a long log
// pages through it by advancing after.
func (s *Store) ReadEvents(ctx context.Context, sessionID string, after, upto int64, limit int) ([]Event, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("state: read events: limit must be positive, got %d", limit)
	}
	rows, err := s.Read.QueryContext(ctx, readEvents, sessionID, after, upto, limit)
	if err != nil {
		return nil, fmt.Errorf("state: read events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var events []Event
	for rows.Next() {
		var e Event
		var data string
		if err := rows.Scan(&e.ID, &e.Seq, &e.Type, &e.Version, &e.CreatedMs, &data, &e.WorkspaceID); err != nil {
			return nil, fmt.Errorf("state: read event: %w", err)
		}
		e.SessionID = sessionID
		e.Data = []byte(data)
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read events: %w", err)
	}
	return events, nil
}

// Watermark returns the sequence of the session's last durable event, or 0
// when the session has no events yet.
func (s *Store) Watermark(ctx context.Context, sessionID string) (int64, error) {
	var watermark int64
	err := s.Read.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) FROM events WHERE session_id = ?`, sessionID,
	).Scan(&watermark)
	if err != nil {
		return 0, fmt.Errorf("state: read watermark: %w", err)
	}
	return watermark, nil
}
