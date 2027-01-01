package state

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"

	"github.com/ijkzen/artemis/protocol"
)

var errInvalidWorktreeMarkerPath = errors.New("state: worktree marker path must be absolute")

// WorktreeMarker is one persisted worktree-creation timeline fact projected
// from worktree.session.created. It lives outside messages so it never
// enters model context, and its seq orders it before the first prompt.
type WorktreeMarker struct {
	SessionID    string
	Seq          int64
	WorktreePath string
	SHA          string
	Ref          string
	Output       string
	CopiedFiles  int64
	CreatedMs    int64
}

func init() {
	projections[eventKey{protocol.EventWorktreeSessionCreated, protocol.EventVersion1}] = projection{
		apply: projectWorktreeSessionCreated,
	}
}

func projectWorktreeSessionCreated(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	created := data.(*protocol.WorktreeSessionCreatedData)
	if created.WorktreePath == "" || !filepath.IsAbs(created.WorktreePath) {
		return errInvalidWorktreeMarkerPath
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO session_worktree_markers
			(session_id, seq, worktree_path, sha, ref, output, copied_files, created_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (session_id, seq) DO UPDATE SET
			worktree_path = excluded.worktree_path, sha = excluded.sha,
			ref = excluded.ref, output = excluded.output,
			copied_files = excluded.copied_files`,
		e.SessionID, e.Seq, created.WorktreePath, created.SHA, created.Ref,
		created.Output, created.CopiedFiles, e.CreatedMs)
	return err
}

func listWorktreeMarkers(ctx context.Context, q queryContexter, sessionID string) ([]WorktreeMarker, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT session_id, seq, worktree_path, sha, ref, output, copied_files, created_ms
		FROM session_worktree_markers WHERE session_id = ? ORDER BY seq`, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var markers []WorktreeMarker
	for rows.Next() {
		var m WorktreeMarker
		if err := rows.Scan(&m.SessionID, &m.Seq, &m.WorktreePath, &m.SHA, &m.Ref,
			&m.Output, &m.CopiedFiles, &m.CreatedMs); err != nil {
			return nil, err
		}
		markers = append(markers, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return markers, nil
}

// WorktreeMarkers returns one session's persisted worktree markers ordered by seq.
func (s *Store) WorktreeMarkers(ctx context.Context, sessionID string) ([]WorktreeMarker, error) {
	return listWorktreeMarkers(ctx, s.Read, sessionID)
}
