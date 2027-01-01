package state

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ijkzen/artemis/protocol"
)

// KanbanStatus is one fixed kanban column value.
type KanbanStatus string

const (
	KanbanStatusTodo  KanbanStatus = "todo"
	KanbanStatusDoing KanbanStatus = "doing"
	KanbanStatusDone  KanbanStatus = "done"
)

// Valid reports whether s is one of the three fixed columns.
func (s KanbanStatus) Valid() bool {
	return s == KanbanStatusTodo || s == KanbanStatusDoing || s == KanbanStatusDone
}

// Kanban store errors, matched with errors.Is.
var (
	ErrKanbanBoardNotFound = errors.New("state: kanban board not found")
	ErrKanbanCardNotFound  = errors.New("state: kanban card not found")
	ErrKanbanBoardConflict = errors.New("state: kanban board revision conflict")
	ErrKanbanCardConflict  = errors.New("state: kanban card revision conflict")
	ErrKanbanOrderConflict = errors.New("state: kanban order revision or anchor conflict")
	ErrKanbanBoardArchived = errors.New("state: kanban board is archived")
	ErrKanbanInvalidInput  = errors.New("state: invalid kanban input")
	ErrKanbanInvalidCursor = errors.New("state: invalid kanban cursor")
)

// KanbanBoard is one project-owned board row.
type KanbanBoard struct {
	ID            string
	WorkspaceID   string
	Name          string
	ArchivedAt    *int64
	Revision      int64
	CardsRevision int64
	CreatedMs     int64
	UpdatedMs     int64
}

// KanbanCard is one card row belonging to one board.
type KanbanCard struct {
	ID        string
	BoardID   string
	Status    KanbanStatus
	Title     string
	Notes     string
	Position  string
	Revision  int64
	CreatedMs int64
	UpdatedMs int64
}

// KanbanBoardCreate creates a named board.
type KanbanBoardCreate struct {
	Name string
}

// KanbanBoardUpdate applies baseRevision CAS to name and/or archived.
type KanbanBoardUpdate struct {
	BaseRevision int64
	Name         *string
	Archived     *bool
}

// KanbanCardCreate inserts a card at the top of its status column.
type KanbanCardCreate struct {
	Status KanbanStatus
	Title  string
	Notes  string
}

// KanbanCardUpdate applies baseRevision CAS to card fields; a status change
// also appends the card to the target column and bumps cards_revision.
type KanbanCardUpdate struct {
	BaseRevision int64
	Title        *string
	Notes        *string
	Status       *KanbanStatus
}

// KanbanCardMove inserts a card before BeforeCardID (or at column end when nil)
// after checking BaseCardsRevision.
type KanbanCardMove struct {
	BaseCardsRevision int64
	Status            KanbanStatus
	BeforeCardID      *string
}

// KanbanCardMutation returns the affected card and the board's current cards_revision.
type KanbanCardMutation struct {
	Card          KanbanCard
	CardsRevision int64
}

// KanbanCardSearchHit pairs a matched card with its parent board display facts.
type KanbanCardSearchHit struct {
	Card            KanbanCard
	BoardName       string
	BoardArchivedAt *int64
}

const (
	kanbanBoardCols = `id, workspace_id, name, archived_at, revision, cards_revision, created_ms, updated_ms`
	kanbanCardCols  = `id, board_id, status, title, notes, position, revision, created_ms, updated_ms`

	// Fixed column order for board detail reads.
	kanbanStatusOrderSQL = `CASE status WHEN 'todo' THEN 0 WHEN 'doing' THEN 1 WHEN 'done' THEN 2 END, position COLLATE BINARY ASC, id ASC`
)

func kanbanLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 200 {
		return 200
	}
	return limit
}

// Input errors never include the rejected name/title/notes text.
func validateKanbanBoardName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	n := utf8.RuneCountInString(trimmed)
	if n < 1 || n > 120 {
		return "", fmt.Errorf("%w: board name must be 1..120 runes", ErrKanbanInvalidInput)
	}
	return trimmed, nil
}

func validateKanbanCardTitle(title string) (string, error) {
	trimmed := strings.TrimSpace(title)
	n := utf8.RuneCountInString(trimmed)
	if n < 1 || n > 200 {
		return "", fmt.Errorf("%w: card title must be 1..200 runes", ErrKanbanInvalidInput)
	}
	return trimmed, nil
}

func normalizeKanbanNotes(notes string) (string, error) {
	normalized := strings.ReplaceAll(notes, "\r\n", "\n")
	if utf8.RuneCountInString(normalized) > 4000 {
		return "", fmt.Errorf("%w: card notes must be at most 4000 runes", ErrKanbanInvalidInput)
	}
	return normalized, nil
}

func scanKanbanBoard(row rowScanner) (KanbanBoard, error) {
	var b KanbanBoard
	var archived sql.NullInt64
	err := row.Scan(&b.ID, &b.WorkspaceID, &b.Name, &archived, &b.Revision, &b.CardsRevision, &b.CreatedMs, &b.UpdatedMs)
	b.ArchivedAt = int64Ptr(archived)
	return b, err
}

func scanKanbanCard(row rowScanner) (KanbanCard, error) {
	var c KanbanCard
	var status string
	err := row.Scan(&c.ID, &c.BoardID, &status, &c.Title, &c.Notes, &c.Position, &c.Revision, &c.CreatedMs, &c.UpdatedMs)
	c.Status = KanbanStatus(status)
	return c, err
}

func kanbanWorkspaceExists(ctx context.Context, q queryRower, workspaceID string) error {
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM workspaces WHERE id = ?`, workspaceID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: workspace %s", ErrNotFound, workspaceID)
	}
	if err != nil {
		return fmt.Errorf("state: check kanban workspace: %w", err)
	}
	return nil
}

// loadKanbanBoard returns ErrKanbanBoardNotFound both when the board is missing
// and when it belongs to a different workspace (never leaks cross-workspace rows).
func loadKanbanBoard(ctx context.Context, q queryRower, workspaceID, boardID string) (KanbanBoard, error) {
	b, err := scanKanbanBoard(q.QueryRowContext(ctx,
		`SELECT `+kanbanBoardCols+` FROM kanban_boards WHERE id = ? AND workspace_id = ?`, boardID, workspaceID))
	if errors.Is(err, sql.ErrNoRows) {
		return KanbanBoard{}, fmt.Errorf("%w: %s", ErrKanbanBoardNotFound, boardID)
	}
	if err != nil {
		return KanbanBoard{}, fmt.Errorf("state: read kanban board: %w", err)
	}
	return b, nil
}

func loadKanbanCard(ctx context.Context, q queryRower, boardID, cardID string) (KanbanCard, error) {
	c, err := scanKanbanCard(q.QueryRowContext(ctx,
		`SELECT `+kanbanCardCols+` FROM kanban_cards WHERE id = ? AND board_id = ?`, cardID, boardID))
	if errors.Is(err, sql.ErrNoRows) {
		return KanbanCard{}, fmt.Errorf("%w: %s", ErrKanbanCardNotFound, cardID)
	}
	if err != nil {
		return KanbanCard{}, fmt.Errorf("state: read kanban card: %w", err)
	}
	return c, nil
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// encodeKanbanBoardCursor encodes (created_ms, id) as raw URL base64 JSON.
func encodeKanbanBoardCursor(createdMs int64, id string) (string, error) {
	payload := struct {
		CreatedMs int64  `json:"c"`
		ID        string `json:"i"`
	}{createdMs, id}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("state: encode kanban board cursor: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeKanbanBoardCursor(cursor string) (int64, string, error) {
	var payload struct {
		CreatedMs *int64  `json:"c"`
		ID        *string `json:"i"`
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || json.Unmarshal(raw, &payload) != nil ||
		payload.CreatedMs == nil || payload.ID == nil || *payload.ID == "" {
		return 0, "", fmt.Errorf("%w: malformed board cursor", ErrKanbanInvalidCursor)
	}
	return *payload.CreatedMs, *payload.ID, nil
}

func kanbanSearchQueryHash(q string, includeArchived bool) string {
	sum := sha256.Sum256([]byte(q + "\x00" + strconv.FormatBool(includeArchived)))
	return hex.EncodeToString(sum[:8])
}

type kanbanSearchCursor struct {
	Rank      int64
	UpdatedMs int64
	ID        string
}

func encodeKanbanSearchCursor(c kanbanSearchCursor, queryHash string) (string, error) {
	payload := struct {
		Rank      int64  `json:"r"`
		UpdatedMs int64  `json:"u"`
		ID        string `json:"i"`
		QueryHash string `json:"q"`
	}{c.Rank, c.UpdatedMs, c.ID, queryHash}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("state: encode kanban search cursor: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeKanbanSearchCursor(cursor, queryHash string) (kanbanSearchCursor, error) {
	var payload struct {
		Rank      *int64  `json:"r"`
		UpdatedMs *int64  `json:"u"`
		ID        *string `json:"i"`
		QueryHash *string `json:"q"`
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || json.Unmarshal(raw, &payload) != nil ||
		payload.Rank == nil || payload.UpdatedMs == nil || payload.ID == nil || payload.QueryHash == nil ||
		*payload.ID == "" || *payload.Rank < 0 || *payload.Rank > 3 || *payload.QueryHash != queryHash {
		return kanbanSearchCursor{}, fmt.Errorf("%w: invalid search cursor", ErrKanbanInvalidCursor)
	}
	return kanbanSearchCursor{Rank: *payload.Rank, UpdatedMs: *payload.UpdatedMs, ID: *payload.ID}, nil
}

// escapeKanbanLike escapes LIKE metacharacters so user input matches literally.
func escapeKanbanLike(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\', '%', '_':
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func (s *Store) ListKanbanBoards(ctx context.Context, workspaceID string, includeArchived bool, cursor string, limit int) ([]KanbanBoard, string, error) {
	if err := kanbanWorkspaceExists(ctx, s.Read, workspaceID); err != nil {
		return nil, "", err
	}
	limit = kanbanLimit(limit)
	afterCreated, afterID := int64(0), ""
	if cursor != "" {
		var err error
		afterCreated, afterID, err = decodeKanbanBoardCursor(cursor)
		if err != nil {
			return nil, "", err
		}
	}

	query := `SELECT ` + kanbanBoardCols + ` FROM kanban_boards WHERE workspace_id = ?`
	args := []any{workspaceID}
	if !includeArchived {
		query += ` AND archived_at IS NULL`
	}
	if cursor != "" {
		query += ` AND (created_ms > ? OR (created_ms = ? AND id > ?))`
		args = append(args, afterCreated, afterCreated, afterID)
	}
	query += ` ORDER BY created_ms ASC, id ASC LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.Read.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, "", fmt.Errorf("state: list kanban boards: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]KanbanBoard, 0, limit+1)
	for rows.Next() {
		b, err := scanKanbanBoard(rows)
		if err != nil {
			return nil, "", fmt.Errorf("state: scan kanban board: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("state: list kanban boards: %w", err)
	}
	_ = rows.Close()

	if len(out) > limit {
		last := out[limit-1]
		next, err := encodeKanbanBoardCursor(last.CreatedMs, last.ID)
		if err != nil {
			return nil, "", err
		}
		return out[:limit], next, nil
	}
	return out, "", nil
}

func (s *Store) CreateKanbanBoard(ctx context.Context, workspaceID string, input KanbanBoardCreate) (*KanbanBoard, error) {
	if protocol.IsLooseWorkspace(workspaceID) {
		return nil, fmt.Errorf("%w: workspace %s", ErrWorkspaceManaged, workspaceID)
	}
	now := nowMs()
	board := &KanbanBoard{
		ID:            protocol.NewID(protocol.PrefixKanbanBoard),
		WorkspaceID:   workspaceID,
		Name:          input.Name,
		ArchivedAt:    nil,
		Revision:      1,
		CardsRevision: 1,
		CreatedMs:     now,
		UpdatedMs:     now,
	}
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if err := kanbanWorkspaceExists(ctx, w.tx, workspaceID); err != nil {
			return err
		}
		name, err := validateKanbanBoardName(input.Name)
		if err != nil {
			return err
		}
		board.Name = name
		_, err = w.tx.ExecContext(ctx, `
			INSERT INTO kanban_boards (id, workspace_id, name, archived_at, revision, cards_revision, created_ms, updated_ms)
			VALUES (?, ?, ?, NULL, 1, 1, ?, ?)`,
			board.ID, board.WorkspaceID, board.Name, board.CreatedMs, board.UpdatedMs)
		if err != nil {
			return fmt.Errorf("state: insert kanban board: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return board, nil
}

func (s *Store) GetKanbanBoard(ctx context.Context, workspaceID, boardID string) (*KanbanBoard, []KanbanCard, error) {
	if err := kanbanWorkspaceExists(ctx, s.Read, workspaceID); err != nil {
		return nil, nil, err
	}
	board, err := loadKanbanBoard(ctx, s.Read, workspaceID, boardID)
	if err != nil {
		return nil, nil, err
	}
	rows, err := s.Read.QueryContext(ctx,
		`SELECT `+kanbanCardCols+` FROM kanban_cards WHERE board_id = ? ORDER BY `+kanbanStatusOrderSQL, boardID)
	if err != nil {
		return nil, nil, fmt.Errorf("state: list kanban board cards: %w", err)
	}
	defer func() { _ = rows.Close() }()

	cards := make([]KanbanCard, 0)
	for rows.Next() {
		c, err := scanKanbanCard(rows)
		if err != nil {
			return nil, nil, fmt.Errorf("state: scan kanban card: %w", err)
		}
		cards = append(cards, c)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("state: list kanban board cards: %w", err)
	}
	return &board, cards, nil
}

func (s *Store) UpdateKanbanBoard(ctx context.Context, workspaceID, boardID string, input KanbanBoardUpdate) (*KanbanBoard, error) {
	var updated KanbanBoard
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		board, err := loadKanbanBoard(ctx, w.tx, workspaceID, boardID)
		if err != nil {
			return err
		}
		if input.Name == nil && input.Archived == nil {
			return fmt.Errorf("%w: board update has no fields", ErrKanbanInvalidInput)
		}
		if input.BaseRevision != board.Revision {
			return fmt.Errorf("%w: board %s", ErrKanbanBoardConflict, boardID)
		}

		targetName := board.Name
		if input.Name != nil {
			targetName, err = validateKanbanBoardName(*input.Name)
			if err != nil {
				return err
			}
		}
		targetArchivedAt := board.ArchivedAt
		if input.Archived != nil {
			if *input.Archived {
				if targetArchivedAt == nil {
					now := nowMs()
					targetArchivedAt = &now
				}
			} else {
				targetArchivedAt = nil
			}
		}

		// An archived board stays read-only until this update unarchives it;
		// unarchive alone or unarchive+rename together is allowed.
		if board.ArchivedAt != nil && targetName != board.Name && targetArchivedAt != nil {
			return fmt.Errorf("%w: cannot rename archived board %s", ErrKanbanBoardArchived, boardID)
		}

		if targetName == board.Name && equalInt64Ptr(targetArchivedAt, board.ArchivedAt) {
			updated = board
			return nil
		}

		now := nowMs()
		next := board
		next.Name = targetName
		next.ArchivedAt = targetArchivedAt
		next.Revision = board.Revision + 1
		next.UpdatedMs = now
		_, err = w.tx.ExecContext(ctx, `
			UPDATE kanban_boards SET name = ?, archived_at = ?, revision = ?, updated_ms = ?
			WHERE id = ? AND workspace_id = ?`,
			next.Name, nullInt64(next.ArchivedAt), next.Revision, next.UpdatedMs, boardID, workspaceID)
		if err != nil {
			return fmt.Errorf("state: update kanban board: %w", err)
		}
		updated = next
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &updated, nil
}

func (s *Store) DeleteKanbanBoard(ctx context.Context, workspaceID, boardID string) error {
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		var id string
		err := w.tx.QueryRowContext(ctx,
			`SELECT id FROM kanban_boards WHERE id = ? AND workspace_id = ?`, boardID, workspaceID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s", ErrKanbanBoardNotFound, boardID)
		}
		if err != nil {
			return fmt.Errorf("state: check kanban board delete: %w", err)
		}
		// Foreign key cascade removes kanban_cards rows.
		if _, err := w.tx.ExecContext(ctx, `DELETE FROM kanban_boards WHERE id = ? AND workspace_id = ?`, boardID, workspaceID); err != nil {
			return fmt.Errorf("state: delete kanban board: %w", err)
		}
		return nil
	})
}

func (s *Store) CreateKanbanCard(ctx context.Context, workspaceID, boardID string, input KanbanCardCreate) (*KanbanCardMutation, error) {
	var result KanbanCardMutation
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		board, err := loadKanbanBoard(ctx, w.tx, workspaceID, boardID)
		if err != nil {
			return err
		}
		// Validation order: board existence -> field validation -> archived check.
		if !input.Status.Valid() {
			return fmt.Errorf("%w: invalid card status", ErrKanbanInvalidInput)
		}
		title, err := validateKanbanCardTitle(input.Title)
		if err != nil {
			return err
		}
		notes, err := normalizeKanbanNotes(input.Notes)
		if err != nil {
			return err
		}
		if board.ArchivedAt != nil {
			return fmt.Errorf("%w: board %s", ErrKanbanBoardArchived, boardID)
		}

		var firstPos sql.NullString
		err = w.tx.QueryRowContext(ctx, `
			SELECT position FROM kanban_cards
			WHERE board_id = ? AND status = ?
			ORDER BY position COLLATE BINARY ASC, id ASC LIMIT 1`,
			boardID, string(input.Status)).Scan(&firstPos)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("state: read top kanban card position: %w", err)
		}
		var b *string
		if firstPos.Valid {
			b = &firstPos.String
		}
		pos := generateKeyBetween(nil, b)
		now := nowMs()
		card := KanbanCard{
			ID:        protocol.NewID(protocol.PrefixKanbanCard),
			BoardID:   boardID,
			Status:    input.Status,
			Title:     title,
			Notes:     notes,
			Position:  pos,
			Revision:  1,
			CreatedMs: now,
			UpdatedMs: now,
		}
		if _, err := w.tx.ExecContext(ctx, `
			INSERT INTO kanban_cards (id, board_id, status, title, notes, position, revision, created_ms, updated_ms)
			VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`,
			card.ID, card.BoardID, string(card.Status), card.Title, card.Notes, card.Position, card.CreatedMs, card.UpdatedMs); err != nil {
			return fmt.Errorf("state: insert kanban card: %w", err)
		}
		if _, err := w.tx.ExecContext(ctx, `
			UPDATE kanban_boards SET cards_revision = cards_revision + 1, updated_ms = ? WHERE id = ?`,
			now, boardID); err != nil {
			return fmt.Errorf("state: bump kanban cards revision: %w", err)
		}
		result = KanbanCardMutation{Card: card, CardsRevision: board.CardsRevision + 1}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *Store) UpdateKanbanCard(ctx context.Context, workspaceID, boardID, cardID string, input KanbanCardUpdate) (*KanbanCardMutation, error) {
	var result KanbanCardMutation
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		board, err := loadKanbanBoard(ctx, w.tx, workspaceID, boardID)
		if err != nil {
			return err
		}
		card, err := loadKanbanCard(ctx, w.tx, boardID, cardID)
		if err != nil {
			return err
		}
		if input.Title == nil && input.Notes == nil && input.Status == nil {
			return fmt.Errorf("%w: card update has no fields", ErrKanbanInvalidInput)
		}
		// Deterministic check order: existence -> archived -> CAS -> field values.
		if board.ArchivedAt != nil {
			return fmt.Errorf("%w: board %s", ErrKanbanBoardArchived, boardID)
		}
		if input.BaseRevision != card.Revision {
			return fmt.Errorf("%w: card %s", ErrKanbanCardConflict, cardID)
		}

		title := card.Title
		if input.Title != nil {
			title, err = validateKanbanCardTitle(*input.Title)
			if err != nil {
				return err
			}
		}
		notes := card.Notes
		if input.Notes != nil {
			notes, err = normalizeKanbanNotes(*input.Notes)
			if err != nil {
				return err
			}
		}
		targetStatus := card.Status
		if input.Status != nil {
			targetStatus = *input.Status
		}
		if !targetStatus.Valid() {
			return fmt.Errorf("%w: invalid card status", ErrKanbanInvalidInput)
		}

		statusChanged := targetStatus != card.Status
		position := card.Position
		if statusChanged {
			var lastPos sql.NullString
			err = w.tx.QueryRowContext(ctx, `
				SELECT position FROM kanban_cards
				WHERE board_id = ? AND status = ? AND id <> ?
				ORDER BY position COLLATE BINARY DESC, id DESC LIMIT 1`,
				boardID, string(targetStatus), cardID).Scan(&lastPos)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("state: read last target column position: %w", err)
			}
			var a *string
			if lastPos.Valid {
				a = &lastPos.String
			}
			position = generateKeyBetween(a, nil)
		}

		changed := title != card.Title || notes != card.Notes || statusChanged || position != card.Position
		if !changed {
			result = KanbanCardMutation{Card: card, CardsRevision: board.CardsRevision}
			return nil
		}

		now := nowMs()
		next := card
		next.Title = title
		next.Notes = notes
		next.Status = targetStatus
		next.Position = position
		next.Revision = card.Revision + 1
		next.UpdatedMs = now
		if _, err := w.tx.ExecContext(ctx, `
			UPDATE kanban_cards SET title = ?, notes = ?, status = ?, position = ?, revision = ?, updated_ms = ?
			WHERE id = ? AND board_id = ?`,
			next.Title, next.Notes, string(next.Status), next.Position, next.Revision, next.UpdatedMs, cardID, boardID); err != nil {
			return fmt.Errorf("state: update kanban card: %w", err)
		}
		cardsRevision := board.CardsRevision
		if statusChanged {
			cardsRevision++
			if _, err := w.tx.ExecContext(ctx, `
				UPDATE kanban_boards SET cards_revision = cards_revision + 1, updated_ms = ? WHERE id = ?`,
				now, boardID); err != nil {
				return fmt.Errorf("state: bump kanban cards revision: %w", err)
			}
		} else if _, err := w.tx.ExecContext(ctx, `
			UPDATE kanban_boards SET updated_ms = ? WHERE id = ?`,
			now, boardID); err != nil {
			return fmt.Errorf("state: touch kanban board updated_ms: %w", err)
		}
		result = KanbanCardMutation{Card: next, CardsRevision: cardsRevision}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *Store) MoveKanbanCard(ctx context.Context, workspaceID, boardID, cardID string, input KanbanCardMove) (*KanbanCardMutation, error) {
	var result KanbanCardMutation
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		board, err := loadKanbanBoard(ctx, w.tx, workspaceID, boardID)
		if err != nil {
			return err
		}
		card, err := loadKanbanCard(ctx, w.tx, boardID, cardID)
		if err != nil {
			return err
		}
		if board.ArchivedAt != nil {
			return fmt.Errorf("%w: board %s", ErrKanbanBoardArchived, boardID)
		}
		if input.BaseCardsRevision != board.CardsRevision {
			return fmt.Errorf("%w: board %s cards_revision mismatch", ErrKanbanOrderConflict, boardID)
		}
		if !input.Status.Valid() {
			return fmt.Errorf("%w: invalid target status", ErrKanbanInvalidInput)
		}

		// Target column without the moved card, in canonical column order.
		rows, err := w.tx.QueryContext(ctx, `
			SELECT id, position FROM kanban_cards
			WHERE board_id = ? AND status = ? AND id <> ?
			ORDER BY position COLLATE BINARY ASC, id ASC`,
			boardID, string(input.Status), cardID)
		if err != nil {
			return fmt.Errorf("state: read target column for move: %w", err)
		}
		restIDs := make([]string, 0)
		restPos := make([]string, 0)
		for rows.Next() {
			var id, pos string
			if err := rows.Scan(&id, &pos); err != nil {
				_ = rows.Close()
				return fmt.Errorf("state: scan target column row: %w", err)
			}
			restIDs = append(restIDs, id)
			restPos = append(restPos, pos)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("state: read target column for move: %w", err)
		}
		_ = rows.Close()

		idx := len(restIDs)
		if input.BeforeCardID != nil {
			found := -1
			for i, id := range restIDs {
				if id == *input.BeforeCardID {
					found = i
					break
				}
			}
			if found < 0 {
				return fmt.Errorf("%w: anchor card is not in target column", ErrKanbanOrderConflict)
			}
			idx = found
		}

		if card.Status == input.Status {
			// Pure no-op iff removing the card and reinserting at idx leaves
			// the exact full target column ID sequence unchanged.
			fullRows, err := w.tx.QueryContext(ctx, `
				SELECT id FROM kanban_cards
				WHERE board_id = ? AND status = ?
				ORDER BY position COLLATE BINARY ASC, id ASC`,
				boardID, string(input.Status))
			if err != nil {
				return fmt.Errorf("state: read current column order for no-op check: %w", err)
			}
			fullIDs := make([]string, 0)
			for fullRows.Next() {
				var id string
				if err := fullRows.Scan(&id); err != nil {
					_ = fullRows.Close()
					return fmt.Errorf("state: scan current column id: %w", err)
				}
				fullIDs = append(fullIDs, id)
			}
			if err := fullRows.Err(); err != nil {
				_ = fullRows.Close()
				return fmt.Errorf("state: read current column order for no-op check: %w", err)
			}
			_ = fullRows.Close()

			candidate := make([]string, 0, len(restIDs)+1)
			candidate = append(candidate, restIDs[:idx]...)
			candidate = append(candidate, cardID)
			candidate = append(candidate, restIDs[idx:]...)
			if len(candidate) == len(fullIDs) {
				same := true
				for i := range fullIDs {
					if candidate[i] != fullIDs[i] {
						same = false
						break
					}
				}
				if same {
					result = KanbanCardMutation{Card: card, CardsRevision: board.CardsRevision}
					return nil
				}
			}
		}

		var prevPos, nextPos *string
		if idx > 0 {
			p := restPos[idx-1]
			prevPos = &p
		}
		if idx < len(restPos) {
			n := restPos[idx]
			nextPos = &n
		}
		newKey := generateKeyBetween(prevPos, nextPos)
		now := nowMs()
		next := card
		next.Status = input.Status
		next.Position = newKey
		next.Revision = card.Revision + 1
		next.UpdatedMs = now
		if _, err := w.tx.ExecContext(ctx, `
			UPDATE kanban_cards SET status = ?, position = ?, revision = ?, updated_ms = ?
			WHERE id = ? AND board_id = ?`,
			string(next.Status), next.Position, next.Revision, next.UpdatedMs, cardID, boardID); err != nil {
			return fmt.Errorf("state: move kanban card: %w", err)
		}
		if _, err := w.tx.ExecContext(ctx, `
			UPDATE kanban_boards SET cards_revision = cards_revision + 1, updated_ms = ? WHERE id = ?`,
			now, boardID); err != nil {
			return fmt.Errorf("state: bump kanban cards revision after move: %w", err)
		}
		result = KanbanCardMutation{Card: next, CardsRevision: board.CardsRevision + 1}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *Store) DeleteKanbanCard(ctx context.Context, workspaceID, boardID, cardID string, baseRevision int64) error {
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		board, err := loadKanbanBoard(ctx, w.tx, workspaceID, boardID)
		if err != nil {
			return err
		}
		card, err := loadKanbanCard(ctx, w.tx, boardID, cardID)
		if err != nil {
			return err
		}
		if board.ArchivedAt != nil {
			return fmt.Errorf("%w: board %s", ErrKanbanBoardArchived, boardID)
		}
		if card.Revision != baseRevision {
			return fmt.Errorf("%w: card %s", ErrKanbanCardConflict, cardID)
		}
		if _, err := w.tx.ExecContext(ctx, `DELETE FROM kanban_cards WHERE id = ? AND board_id = ?`, cardID, boardID); err != nil {
			return fmt.Errorf("state: delete kanban card: %w", err)
		}
		if _, err := w.tx.ExecContext(ctx, `
			UPDATE kanban_boards SET cards_revision = cards_revision + 1, updated_ms = ? WHERE id = ?`,
			nowMs(), boardID); err != nil {
			return fmt.Errorf("state: bump kanban cards revision after delete: %w", err)
		}
		return nil
	})
}

// Search ranking is deterministic in SQL so keyset pages never drop/duplicate.
// Case handling: lower() folds ASCII; non-ASCII substrings match exact stored bytes.
const kanbanSearchSubquery = `
	SELECT c.id, c.board_id, c.status, c.title, c.notes, c.position, c.revision, c.created_ms, c.updated_ms,
	       b.name AS board_name, b.archived_at AS board_archived_at,
	       CASE WHEN lower(c.title) = ? THEN 0
	            WHEN lower(c.title) LIKE ? ESCAPE '\' THEN 1
	            WHEN lower(c.title) LIKE ? ESCAPE '\' THEN 2
	            ELSE 3 END AS rank
	FROM kanban_cards c
	JOIN kanban_boards b ON b.id = c.board_id
	WHERE b.workspace_id = ?`

const kanbanSearchSelectCols = `id, board_id, status, title, notes, position, revision, created_ms, updated_ms, board_name, board_archived_at`

func (s *Store) SearchKanbanCards(ctx context.Context, workspaceID, query string, includeArchived bool, cursor string, limit int) ([]KanbanCardSearchHit, string, error) {
	if err := kanbanWorkspaceExists(ctx, s.Read, workspaceID); err != nil {
		return nil, "", err
	}
	q := strings.TrimSpace(query)
	qRunes := utf8.RuneCountInString(q)
	if qRunes < 1 || qRunes > 200 {
		return nil, "", fmt.Errorf("%w: search query must be 1..200 runes", ErrKanbanInvalidInput)
	}
	limit = kanbanLimit(limit)
	queryHash := kanbanSearchQueryHash(q, includeArchived)
	var after kanbanSearchCursor
	if cursor != "" {
		var err error
		after, err = decodeKanbanSearchCursor(cursor, queryHash)
		if err != nil {
			return nil, "", err
		}
	}

	lq := strings.ToLower(q)
	escaped := escapeKanbanLike(lq)
	prefixPat := escaped + "%"
	containsPat := "%" + escaped + "%"

	sub := kanbanSearchSubquery
	subArgs := []any{lq, prefixPat, containsPat, workspaceID}
	if !includeArchived {
		sub += ` AND b.archived_at IS NULL`
	}
	sub += ` AND (lower(c.title) LIKE ? ESCAPE '\' OR lower(c.notes) LIKE ? ESCAPE '\')`
	subArgs = append(subArgs, containsPat, containsPat)

	outerWhere := ""
	outerArgs := append([]any{}, subArgs...)
	if cursor != "" {
		outerWhere = ` WHERE (rank > ? OR (rank = ? AND (updated_ms < ? OR (updated_ms = ? AND id < ?))))`
		outerArgs = append(outerArgs, after.Rank, after.Rank, after.UpdatedMs, after.UpdatedMs, after.ID)
	}
	sqlText := `SELECT ` + kanbanSearchSelectCols + `, rank FROM (` + sub + `) AS ranked` + outerWhere +
		` ORDER BY rank ASC, updated_ms DESC, id DESC LIMIT ?`
	outerArgs = append(outerArgs, limit+1)

	rows, err := s.Read.QueryContext(ctx, sqlText, outerArgs...)
	if err != nil {
		return nil, "", fmt.Errorf("state: search kanban cards: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]KanbanCardSearchHit, 0, limit+1)
	ranks := make([]int64, 0, limit+1)
	for rows.Next() {
		var hit KanbanCardSearchHit
		var status string
		var archived sql.NullInt64
		var rank int64
		err := rows.Scan(&hit.Card.ID, &hit.Card.BoardID, &status, &hit.Card.Title, &hit.Card.Notes,
			&hit.Card.Position, &hit.Card.Revision, &hit.Card.CreatedMs, &hit.Card.UpdatedMs,
			&hit.BoardName, &archived, &rank)
		if err != nil {
			return nil, "", fmt.Errorf("state: scan kanban search hit: %w", err)
		}
		hit.Card.Status = KanbanStatus(status)
		hit.BoardArchivedAt = int64Ptr(archived)
		out = append(out, hit)
		ranks = append(ranks, rank)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("state: search kanban cards: %w", err)
	}
	_ = rows.Close()

	if len(out) > limit {
		out = out[:limit]
		ranks = ranks[:limit]
		last := out[len(out)-1]
		next, err := encodeKanbanSearchCursor(kanbanSearchCursor{
			Rank:      ranks[len(ranks)-1],
			UpdatedMs: last.Card.UpdatedMs,
			ID:        last.Card.ID,
		}, queryHash)
		if err != nil {
			return nil, "", err
		}
		return out, next, nil
	}
	return out, "", nil
}
