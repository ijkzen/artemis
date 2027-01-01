package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ijkzen/artemis/protocol"
)

// Session status values. Status is a projection of execution events: idle
// until an execution opens, busy until its terminal event. A failed
// execution leaves the session failed — the marker a client shows until the
// next execution opens, the way the reference shell keeps an errored task
// marked.
const (
	StatusIdle   = "idle"
	StatusBusy   = "busy"
	StatusFailed = "failed"
)

// StatusSettled reports whether a session status is a rest state a session
// can end an export on: idle after a completed or interrupted run, failed
// after a failed one. Only busy — an execution still open — is unsettled.
func StatusSettled(status string) bool {
	return status == StatusIdle || status == StatusFailed
}

// Session is one session record, projected from its event log. WorkspaceID is
// fixed at creation; Directory starts at the workspace root and changes through
// session.moved (an idle worktree/directory move, or a durable move control
// applied by a running execution at a safe Step boundary).
// A child session (subagent) names its parent in ParentID and records its
// Depth; a root session has both zero.
type Session struct {
	ID          string
	WorkspaceID string
	ParentID    string
	Directory   string
	Title       string
	AgentID     string
	// Model is the session's durable provider/model#variant selection. Empty
	// falls through to the agent profile and configuration default.
	Model string
	// ModelOverride marks an explicitly pinned child model selection that
	// outranks the agent profile's configured model.
	ModelOverride bool
	Depth         int64
	Status        string
	// InboxPaused holds the session's queue: pending items wait until the
	// queue resumes. It is a projection of inbox.paused and inbox.resumed.
	InboxPaused bool
	// InboxPauseReason is why the queue is paused, empty when it is not.
	InboxPauseReason protocol.InboxPauseReason
	// WorktreeRoot is the managed worktree checkout root this session's cwd
	// belongs to; empty for sessions running in the workspace root.
	WorktreeRoot string
	CreatedMs    int64
	UpdatedMs    int64
	// UnreadAt is the session's unread marker, Unix milliseconds, 0 when the
	// session is read. It is organizational shell state read from its own
	// table, never a projection of the event log.
	UnreadAt int64
}

// Event errors, matched with errors.Is.
var (
	// ErrUnknownEvent reports an event type or version with no projection.
	// The server never writes an event it cannot project.
	ErrUnknownEvent = errors.New("state: unknown event type or version")
	// ErrSessionBusy reports a session with an active execution.
	ErrSessionBusy = errors.New("state: session has an active execution")
	// ErrEventDataTooLarge reports a payload above MaxEventDataBytes.
	ErrEventDataTooLarge = errors.New("state: event data exceeds the size limit")
)

// MaxEventDataBytes bounds one event payload. Oversized content belongs in a
// blob or tool-output file, never in the log.
const MaxEventDataBytes = 2 << 20 // 2 MiB

// CreateSession creates a root session in the workspace and returns it. Its
// first durable event is session.created; the session record is that event's
// projection. The session's directory is the workspace root.
func (s *Store) CreateSession(ctx context.Context, workspaceID, title string) (*Session, error) {
	workspace, _, err := s.EnsureProjectPrimaryRoot(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	return s.CreateSessionAt(ctx, workspaceID, workspace.Root, "", title)
}

// CreateSessionAt creates a root session whose initial directory is directory
// (an existing canonical directory). When worktreeRoot is non-empty the
// session is bound to that managed worktree checkout root from birth: its
// session.created event already carries Directory and worktreeRoot, so no
// transitional session.moved or location notice is written.
func (s *Store) CreateSessionAt(ctx context.Context, workspaceID, directory, worktreeRoot, title string) (*Session, error) {
	workspace, err := s.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if directory == "" || !filepath.IsAbs(directory) {
		return nil, fmt.Errorf("%w: session directory must be absolute", ErrRootInvalid)
	}
	if info, statErr := os.Stat(directory); statErr != nil || !info.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrWorktreeUnavailable, directory)
	}
	data, err := json.Marshal(protocol.SessionCreatedData{
		WorkspaceID:  workspace.ID,
		Directory:    directory,
		WorktreeRoot: worktreeRoot,
		Title:        title,
		AgentID:      protocol.DefaultAgentID,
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

// CreateChildSession creates a child session under parentID and returns it.
// The child inherits the parent's workspace and directory, records a depth one
// past the parent's, and runs agentID or, when that is empty, the parent's
// profile. The parent and child are read and written in one transaction, so a
// concurrent parent delete cannot leave an orphan.
func (s *Store) CreateChildSession(ctx context.Context, parentID, title, agentID string) (*Session, error) {
	var child Session
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		parent, err := s.readSession(ctx, w.tx, parentID)
		if err != nil {
			return err
		}
		if agentID == "" {
			agentID = parent.AgentID
		}
		if agentID == "" {
			agentID = protocol.DefaultAgentID
		}
		id := protocol.NewID(protocol.PrefixSession)
		data, err := json.Marshal(protocol.SessionCreatedData{
			WorkspaceID: parent.WorkspaceID,
			Directory:   parent.Directory,
			Title:       title,
			ParentID:    parent.ID,
			Depth:       parent.Depth + 1,
			AgentID:     agentID,
		})
		if err != nil {
			return fmt.Errorf("state: encode session.created: %w", err)
		}
		if _, err := w.append(ctx, id, protocol.EventSessionCreated, protocol.EventVersion1, data,
			projections[eventKey{protocol.EventSessionCreated, protocol.EventVersion1}]); err != nil {
			return err
		}
		created, err := s.readSession(ctx, w.tx, id)
		if err != nil {
			return err
		}
		child = *created
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &child, nil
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

// SetSessionModel appends session.model.changed and returns the updated
// session. The exact provider/model#variant string is validated by the caller;
// state stores it verbatim so the selection survives a restart.
func (s *Store) SetSessionModel(ctx context.Context, sessionID, model string) (*Session, error) {
	return s.setSessionModel(ctx, sessionID, model, false)
}

// SetSessionOverrideModel appends session.model.changed with override=true. A
// subagent create or continuation uses it to pin the resolved child model so
// that selection outranks the agent profile's configured model.
func (s *Store) SetSessionOverrideModel(ctx context.Context, sessionID, model string) (*Session, error) {
	return s.setSessionModel(ctx, sessionID, model, true)
}

func (s *Store) setSessionModel(ctx context.Context, sessionID, model string, override bool) (*Session, error) {
	data, err := json.Marshal(protocol.SessionModelChangedData{Model: model, Override: override})
	if err != nil {
		return nil, fmt.Errorf("state: encode session.model.changed: %w", err)
	}
	if _, err := s.Append(ctx, sessionID, protocol.EventSessionModelChanged, protocol.EventVersion1, data); err != nil {
		return nil, err
	}
	return s.GetSession(ctx, sessionID)
}

// SetSessionAgent appends session.agent.changed and returns the updated
// session. An empty selection stores verbatim; the turn pins the server's
// built-in build profile when the session names none.
func (s *Store) SetSessionAgent(ctx context.Context, sessionID, agent string) (*Session, error) {
	data, err := json.Marshal(protocol.SessionAgentChangedData{Agent: agent})
	if err != nil {
		return nil, fmt.Errorf("state: encode session.agent.changed: %w", err)
	}
	if _, err := s.Append(ctx, sessionID, protocol.EventSessionAgentChanged, protocol.EventVersion1, data); err != nil {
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
	// The queue's pause columns arrived at 0026. A database that stopped at
	// an older migration — the migration tests' old-phase handles — has no
	// such columns to read; every real store has migrated past it at open.
	if s.SchemaVersion >= 26 {
		err := q.QueryRowContext(ctx, `
			SELECT id, workspace_id, COALESCE(parent_id, ''), directory, title, agent_id, depth,
			       status, inbox_paused, inbox_pause_reason, created_ms, updated_ms, model, model_override
			FROM sessions WHERE id = ?`, id,
		).Scan(&session.ID, &session.WorkspaceID, &session.ParentID, &session.Directory,
			&session.Title, &session.AgentID, &session.Depth, &session.Status,
			&session.InboxPaused, &session.InboxPauseReason,
			&session.CreatedMs, &session.UpdatedMs, &session.Model, &session.ModelOverride)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: session %s", ErrNotFound, id)
		}
		if err != nil {
			return nil, fmt.Errorf("state: read session: %w", err)
		}
		if s.SchemaVersion >= 31 {
			// The unread marker arrived at 0031; a database that stopped at an
			// older migration has no such table to read.
			session.UnreadAt, err = unreadAtOf(ctx, q, id)
			if err != nil {
				return nil, err
			}
		}
		session.WorktreeRoot = worktreeRootOf(ctx, q, session.ID, s.SchemaVersion)
		return &session, nil
	}
	err := q.QueryRowContext(ctx, `
		SELECT id, workspace_id, COALESCE(parent_id, ''), directory, title, agent_id, depth,
		       status, created_ms, updated_ms, model, model_override
		FROM sessions WHERE id = ?`, id,
	).Scan(&session.ID, &session.WorkspaceID, &session.ParentID, &session.Directory,
		&session.Title, &session.AgentID, &session.Depth, &session.Status,
		&session.CreatedMs, &session.UpdatedMs, &session.Model, &session.ModelOverride)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: session %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read session: %w", err)
	}
	session.WorktreeRoot = worktreeRootOf(ctx, q, session.ID, s.SchemaVersion)
	return &session, nil
}

func worktreeRootOf(ctx context.Context, q queryRower, sessionID string, schemaVersion int64) string {
	if schemaVersion < 39 {
		return ""
	}
	var root sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT worktree_root FROM sessions WHERE id = ?`, sessionID).Scan(&root); err != nil {
		return ""
	}
	return root.String
}

// SessionWorkspace returns the workspace the session belongs to, or an error
// wrapping ErrNotFound.
func (s *Store) SessionWorkspace(ctx context.Context, id string) (string, error) {
	var workspace string
	err := s.Read.QueryRowContext(ctx,
		`SELECT workspace_id FROM sessions WHERE id = ?`, id,
	).Scan(&workspace)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: session %s", ErrNotFound, id)
	}
	if err != nil {
		return "", fmt.Errorf("state: read session workspace: %w", err)
	}
	return workspace, nil
}

// SessionSync performs the session's sync read: the session and the
// watermark its state is valid to, the sequence of its last durable event or
// 0 when it has none. Both come from one statement, so the read is
// consistent.
func (s *Store) SessionSync(ctx context.Context, id string) (*Session, int64, error) {
	var session Session
	var watermark int64
	err := s.Read.QueryRowContext(ctx, `
		SELECT s.id, s.workspace_id, COALESCE(s.parent_id, ''), s.directory, s.title,
		       s.agent_id, s.depth, s.status, s.inbox_paused, s.inbox_pause_reason,
		       s.created_ms, s.updated_ms, s.model, s.model_override,
		       (SELECT COALESCE(MAX(seq), 0) FROM events WHERE session_id = s.id)
		FROM sessions s WHERE s.id = ?`, id,
	).Scan(&session.ID, &session.WorkspaceID, &session.ParentID, &session.Directory,
		&session.Title, &session.AgentID, &session.Depth, &session.Status,
		&session.InboxPaused, &session.InboxPauseReason,
		&session.CreatedMs, &session.UpdatedMs, &session.Model, &session.ModelOverride, &watermark)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, fmt.Errorf("%w: session %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("state: read session sync: %w", err)
	}
	session.WorktreeRoot = worktreeRootOf(ctx, s.Read, session.ID, s.SchemaVersion)
	return &session, watermark, nil
}
