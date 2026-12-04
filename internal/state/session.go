package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// Session status values. Status is a projection of execution events: idle
// until an execution opens, busy until its terminal event.
const (
	StatusIdle = "idle"
	StatusBusy = "busy"
)

// Session is one session record, projected from its event log. WorkspaceID
// and Directory are fixed at creation.
type Session struct {
	ID          string
	WorkspaceID string
	Directory   string
	Title       string
	Status      string
	CreatedMs   int64
	UpdatedMs   int64
}

// Event errors, matched with errors.Is.
var (
	// ErrUnknownEvent reports an event type or version with no projection.
	// The server never writes an event it cannot project.
	ErrUnknownEvent = errors.New("state: unknown event type or version")
	// ErrEventDataTooLarge reports a payload above MaxEventDataBytes.
	ErrEventDataTooLarge = errors.New("state: event data exceeds the size limit")
)

// MaxEventDataBytes bounds one event payload. Oversized content belongs in a
// blob or tool-output file, never in the log.
const MaxEventDataBytes = 2 << 20 // 2 MiB

// CreateSession creates a session in the workspace and returns it. Its first
// durable event is session.created; the session record is that event's
// projection. The session's directory is the workspace root.
func (s *Store) CreateSession(ctx context.Context, workspaceID, title string) (*Session, error) {
	workspace, err := s.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(protocol.SessionCreatedData{
		WorkspaceID: workspace.ID,
		Directory:   workspace.Root,
		Title:       title,
	})
	if err != nil {
		return nil, fmt.Errorf("state: encode session.created: %w", err)
	}
	id := protocol.NewID(protocol.PrefixSession)
	if _, err := s.Append(ctx, id, protocol.EventSessionCreated, protocol.EventVersion1, data); err != nil {
		return nil, err
	}
	return s.GetSession(ctx, id)
}

// RenameSession appends session.renamed and returns the renamed session.
func (s *Store) RenameSession(ctx context.Context, sessionID, title string) (*Session, error) {
	data, err := json.Marshal(protocol.SessionRenamedData{Title: title})
	if err != nil {
		return nil, fmt.Errorf("state: encode session.renamed: %w", err)
	}
	if _, err := s.Append(ctx, sessionID, protocol.EventSessionRenamed, protocol.EventVersion1, data); err != nil {
		return nil, err
	}
	return s.GetSession(ctx, sessionID)
}

// DeleteSession appends session.deleted and removes the session with its
// event log and projections, all in one transaction.
func (s *Store) DeleteSession(ctx context.Context, sessionID string) error {
	_, err := s.Append(ctx, sessionID, protocol.EventSessionDeleted, protocol.EventVersion1, []byte("{}"))
	return err
}

// GetSession returns the session with the given ID, or an error wrapping
// ErrNotFound.
func (s *Store) GetSession(ctx context.Context, id string) (*Session, error) {
	return s.readSession(ctx, s.Read, id)
}

func (s *Store) readSession(ctx context.Context, q queryRower, id string) (*Session, error) {
	var session Session
	err := q.QueryRowContext(ctx, `
		SELECT id, workspace_id, directory, title, status, created_ms, updated_ms
		FROM sessions WHERE id = ?`, id,
	).Scan(&session.ID, &session.WorkspaceID, &session.Directory, &session.Title,
		&session.Status, &session.CreatedMs, &session.UpdatedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: session %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read session: %w", err)
	}
	return &session, nil
}

// SessionSync performs the session's sync read: the session and the
// watermark its state is valid to, the sequence of its last durable event or
// 0 when it has none. Both come from one statement, so the read is
// consistent.
func (s *Store) SessionSync(ctx context.Context, id string) (*Session, int64, error) {
	var session Session
	var watermark int64
	err := s.Read.QueryRowContext(ctx, `
		SELECT s.id, s.workspace_id, s.directory, s.title, s.status, s.created_ms, s.updated_ms,
		       (SELECT COALESCE(MAX(seq), 0) FROM events WHERE session_id = s.id)
		FROM sessions s WHERE s.id = ?`, id,
	).Scan(&session.ID, &session.WorkspaceID, &session.Directory, &session.Title,
		&session.Status, &session.CreatedMs, &session.UpdatedMs, &watermark)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, fmt.Errorf("%w: session %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("state: read session sync: %w", err)
	}
	return &session, watermark, nil
}
