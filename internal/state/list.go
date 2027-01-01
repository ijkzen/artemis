package state

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ijkzen/artemis/protocol"
)

// ErrInvalidCursor reports a list cursor this server did not issue.
var ErrInvalidCursor = errors.New("state: invalid list cursor")

// Every list statement is a constant, composed at compile time: what a client
// sends, the cursor included, is only ever a bound argument, never part of
// the SQL text.
//
// Each listing sorts on one column and breaks ties on the ID, so its order is
// total and a cursor continues exactly after the position it names. No row is
// skipped or repeated across pages.
const (
	// Workspaces are listed in registration order. Ties on created_ms are
	// broken by ID, which is that order inside one millisecond because
	// protocol.NewID is monotonic. The server-managed loose-task workspace
	// is never a project row, so it stays out of the listing.
	workspacesFirst = `
		SELECT id, root, name, name_custom, revision, created_ms, model FROM workspaces
		WHERE id <> ?
		ORDER BY created_ms, id LIMIT ?`
	workspacesAfter = `
		SELECT id, root, name, name_custom, revision, created_ms, model FROM workspaces
		WHERE id <> ? AND (created_ms, id) > (?, ?)
		ORDER BY created_ms, id LIMIT ?`

	sessionsSelect = `
		SELECT sessions.id, sessions.workspace_id, COALESCE(sessions.parent_id, ''), sessions.directory,
		       sessions.title, sessions.agent_id, sessions.depth, sessions.status,
		       sessions.created_ms, sessions.updated_ms, sessions.model, sessions.model_override,
		       COALESCE(session_unread.unread_at, 0), COALESCE(sessions.worktree_root, '')
		FROM sessions
		LEFT JOIN session_unread ON session_unread.session_id = sessions.id`

	// Sessions are listed most recently active first, across every workspace
	// or inside one.
	sessionsEverywhere       = sessionsSelect + ` ORDER BY updated_ms DESC, id DESC LIMIT ?`
	sessionsEverywhereAfter  = sessionsSelect + ` WHERE (updated_ms, id) < (?, ?) ORDER BY updated_ms DESC, id DESC LIMIT ?`
	sessionsInWorkspace      = sessionsSelect + ` WHERE workspace_id = ? ORDER BY updated_ms DESC, id DESC LIMIT ?`
	sessionsInWorkspaceAfter = sessionsSelect + ` WHERE workspace_id = ? AND (updated_ms, id) < (?, ?) ORDER BY updated_ms DESC, id DESC LIMIT ?`
)

// ListWorkspaces returns up to limit workspaces in registration order, plus
// the cursor for the next page. An empty cursor means the last page. Passing
// the returned cursor back continues the listing after its last item.
func (s *Store) ListWorkspaces(ctx context.Context, cursor string, limit int) ([]Workspace, string, error) {
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	// One row past the page tells whether another page follows.
	query, args := workspacesFirst, []any{protocol.LooseWorkspaceID, limit + 1}
	if cursor != "" {
		query, args = workspacesAfter, []any{protocol.LooseWorkspaceID, after.key, after.id, limit + 1}
	}
	rows, err := s.Read.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, "", fmt.Errorf("state: list workspaces: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var workspaces []Workspace
	for rows.Next() {
		var w Workspace
		if err := rows.Scan(&w.ID, &w.Root, &w.Name, &w.CustomName, &w.Revision, &w.CreatedMs, &w.Model); err != nil {
			return nil, "", fmt.Errorf("state: read workspace: %w", err)
		}
		workspaces = append(workspaces, w)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("state: list workspaces: %w", err)
	}
	page, next := trimPage(workspaces, limit,
		func(w Workspace) (int64, string) { return w.CreatedMs, w.ID })
	_ = rows.Close()
	ptrs := make([]*Workspace, len(page))
	for i := range page {
		ptrs[i] = &page[i]
	}
	if err := attachWorkspaceRoots(ctx, s.Read, s.SchemaVersion, ptrs); err != nil {
		return nil, "", err
	}
	return page, next, nil
}

// ListSessions returns up to limit sessions, most recently active first, plus
// the cursor for the next page. An empty workspaceID lists every workspace's
// sessions. An empty cursor means the last page.
func (s *Store) ListSessions(ctx context.Context, workspaceID, cursor string, limit int) ([]Session, string, error) {
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	query, args := sessionPage(workspaceID, after, limit+1)
	rows, err := s.Read.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, "", fmt.Errorf("state: list sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var sessions []Session
	for rows.Next() {
		var session Session
		if err := rows.Scan(&session.ID, &session.WorkspaceID, &session.ParentID, &session.Directory,
			&session.Title, &session.AgentID, &session.Depth, &session.Status,
			&session.CreatedMs, &session.UpdatedMs, &session.Model, &session.ModelOverride,
			&session.UnreadAt, &session.WorktreeRoot); err != nil {
			return nil, "", fmt.Errorf("state: read session: %w", err)
		}
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("state: list sessions: %w", err)
	}
	page, next := trimPage(sessions, limit,
		func(x Session) (int64, string) { return x.UpdatedMs, x.ID })
	return page, next, nil
}

// sessionPage picks the statement and arguments for one page of the session
// list: scoped to a workspace or not, and from the start or after a cursor.
func sessionPage(workspaceID string, after cursorPosition, limit int) (string, []any) {
	switch {
	case workspaceID != "" && after.id != "":
		return sessionsInWorkspaceAfter, []any{workspaceID, after.key, after.id, limit}
	case workspaceID != "":
		return sessionsInWorkspace, []any{workspaceID, limit}
	case after.id != "":
		return sessionsEverywhereAfter, []any{after.key, after.id, limit}
	default:
		return sessionsEverywhere, []any{limit}
	}
}

// trimPage drops the lookahead row every list query fetches, and returns the
// cursor for the next page or "" when this is the last one. position gives an
// item's sort key and ID; together they are where the next page continues.
func trimPage[T any](all []T, limit int, position func(T) (int64, string)) ([]T, string) {
	if len(all) <= limit {
		return all, ""
	}
	all = all[:limit]
	key, id := position(all[len(all)-1])
	return all, encodeCursor(key, id)
}

// cursorPosition is where a paged listing continues.
type cursorPosition struct {
	key int64
	id  string
}

// encodeCursor packs a keyset position into an opaque string. Clients treat
// it as a token and pass it back unchanged.
func encodeCursor(key int64, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(key, 10) + "." + id))
}

// decodeCursor parses a cursor this server issued. An empty cursor is the
// start of the listing.
func decodeCursor(cursor string) (cursorPosition, error) {
	if cursor == "" {
		return cursorPosition{}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return cursorPosition{}, fmt.Errorf("%w: %q", ErrInvalidCursor, cursor)
	}
	key, id, ok := strings.Cut(string(raw), ".")
	if !ok || id == "" {
		return cursorPosition{}, fmt.Errorf("%w: %q", ErrInvalidCursor, cursor)
	}
	n, err := strconv.ParseInt(key, 10, 64)
	if err != nil || n < 0 {
		return cursorPosition{}, fmt.Errorf("%w: %q", ErrInvalidCursor, cursor)
	}
	return cursorPosition{key: n, id: id}, nil
}
