package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// PutCredential stores or replaces one credential. An existing row keeps its
// created_ms; the value and updated_ms are replaced. The value is plaintext
// (ADR-0013), so callers must never hand it to events, exports, or logs.
func (s *Store) PutCredential(ctx context.Context, scope, id, value string) error {
	now := nowMs()
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		_, err := w.tx.ExecContext(ctx, `
			INSERT INTO credentials (scope, id, value, created_ms, updated_ms)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(scope, id) DO UPDATE SET
				value = excluded.value,
				updated_ms = excluded.updated_ms`,
			scope, id, value, now, now)
		if err != nil {
			return fmt.Errorf("state: put credential: %w", err)
		}
		return nil
	})
	return err
}

// GetCredential returns one stored value. found is false when the row does
// not exist.
func (s *Store) GetCredential(ctx context.Context, scope, id string) (value string, found bool, err error) {
	err = s.Read.QueryRowContext(ctx, `
		SELECT value FROM credentials WHERE scope = ? AND id = ?`,
		scope, id).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("state: get credential: %w", err)
	}
	return value, true, nil
}

// DeleteCredential removes one stored value. deleted is false when no row
// matched.
func (s *Store) DeleteCredential(ctx context.Context, scope, id string) (deleted bool, err error) {
	err = s.write(ctx, func(ctx context.Context, w *writeTx) error {
		result, err := w.tx.ExecContext(ctx,
			`DELETE FROM credentials WHERE scope = ? AND id = ?`, scope, id)
		if err != nil {
			return fmt.Errorf("state: delete credential: %w", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("state: delete credential: %w", err)
		}
		deleted = count > 0
		return nil
	})
	return deleted, err
}

// ListCredentialIDs returns the IDs stored under one scope, sorted by ID.
func (s *Store) ListCredentialIDs(ctx context.Context, scope string) ([]string, error) {
	rows, err := s.Read.QueryContext(ctx,
		`SELECT id FROM credentials WHERE scope = ? ORDER BY id`, scope)
	if err != nil {
		return nil, fmt.Errorf("state: list credentials: %w", err)
	}
	defer func() { _ = rows.Close() }()

	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("state: scan credential ID: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list credentials: %w", err)
	}
	return ids, nil
}
