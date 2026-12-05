package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// ErrSavedRuleExists reports a saved rule that already covers the same
// workspace, action, and resource.
var ErrSavedRuleExists = errors.New("state: a saved rule already covers this action and resource")

// SavedRule is one durable workspace-scoped allow rule created by an
// "always" reply. Effect is always allow.
type SavedRule struct {
	ID                string
	WorkspaceID       string
	Action            string
	Resource          string
	CreatedMs         int64
	CreatedByDeviceID string
	LastUsedMs        int64
}

// NewSavedRule is one rule to create.
type NewSavedRule struct {
	Action            string
	Resource          string
	CreatedByDeviceID string
}

const savedRuleSelect = `
	SELECT id, workspace_id, action, resource, created_ms,
	       COALESCE(created_by_device_id, ''), COALESCE(last_used_ms, 0)
	FROM saved_permission_rules`

// ListSavedRules returns the workspace's saved rules in creation order.
func (s *Store) ListSavedRules(ctx context.Context, workspaceID string) ([]SavedRule, error) {
	rows, err := s.Read.QueryContext(ctx, savedRuleSelect+`
		WHERE workspace_id = ? ORDER BY created_ms, id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("state: list saved rules: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var rules []SavedRule
	for rows.Next() {
		rule, err := scanSavedRule(rows)
		if err != nil {
			return nil, err
		}
		rules = append(rules, *rule)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list saved rules: %w", err)
	}
	return rules, nil
}

// GetSavedRule returns one saved rule by ID.
func (s *Store) GetSavedRule(ctx context.Context, id string) (*SavedRule, error) {
	return scanSavedRule(s.Read.QueryRowContext(ctx, savedRuleSelect+` WHERE id = ?`, id))
}

// CreateSavedRules writes every rule in one transaction and returns the
// stored rows. A rule that already exists for the same workspace, action, and
// resource returns the existing row instead of failing, so an "always" reply
// is idempotent.
func (s *Store) CreateSavedRules(ctx context.Context, workspaceID string, rules []NewSavedRule) ([]SavedRule, error) {
	if len(rules) == 0 {
		return nil, nil
	}
	created := make([]SavedRule, 0, len(rules))
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		var exists int
		err := w.tx.QueryRowContext(ctx, `SELECT 1 FROM workspaces WHERE id = ?`, workspaceID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: workspace %s", ErrNotFound, workspaceID)
		}
		if err != nil {
			return fmt.Errorf("state: read workspace for saved rule: %w", err)
		}
		for _, rule := range rules {
			id := protocol.NewID(protocol.PrefixRule)
			_, err := w.tx.ExecContext(ctx, `
				INSERT INTO saved_permission_rules
					(id, workspace_id, action, resource, effect, created_ms, created_by_device_id)
				VALUES (?, ?, ?, ?, 'allow', ?, NULLIF(?, ''))
				ON CONFLICT (workspace_id, action, resource) DO NOTHING`,
				id, workspaceID, rule.Action, rule.Resource, nowMs(), rule.CreatedByDeviceID)
			if err != nil {
				return fmt.Errorf("state: create saved rule: %w", err)
			}
			stored, err := scanSavedRule(w.tx.QueryRowContext(ctx, savedRuleSelect+`
				WHERE workspace_id = ? AND action = ? AND resource = ?`,
				workspaceID, rule.Action, rule.Resource))
			if err != nil {
				return err
			}
			created = append(created, *stored)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// UpdateSavedRule replaces a rule's resource. The workspace, action, and
// effect are immutable.
func (s *Store) UpdateSavedRule(ctx context.Context, id, resource string) (*SavedRule, error) {
	var updated SavedRule
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		existing, err := scanSavedRule(w.tx.QueryRowContext(ctx, savedRuleSelect+` WHERE id = ?`, id))
		if err != nil {
			return err
		}
		var conflict int
		err = w.tx.QueryRowContext(ctx, `
			SELECT 1 FROM saved_permission_rules
			WHERE workspace_id = ? AND action = ? AND resource = ? AND id != ?`,
			existing.WorkspaceID, existing.Action, resource, id,
		).Scan(&conflict)
		switch {
		case err == nil:
			return fmt.Errorf("%w: %s %s", ErrSavedRuleExists, existing.Action, resource)
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("state: check saved rule uniqueness: %w", err)
		}
		if _, err := w.tx.ExecContext(ctx,
			`UPDATE saved_permission_rules SET resource = ? WHERE id = ?`, resource, id,
		); err != nil {
			return fmt.Errorf("state: update saved rule: %w", err)
		}
		stored, err := scanSavedRule(w.tx.QueryRowContext(ctx, savedRuleSelect+` WHERE id = ?`, id))
		if err != nil {
			return err
		}
		updated = *stored
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &updated, nil
}

// DeleteSavedRule removes one saved rule.
func (s *Store) DeleteSavedRule(ctx context.Context, id string) error {
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		result, err := w.tx.ExecContext(ctx, `DELETE FROM saved_permission_rules WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("state: delete saved rule: %w", err)
		}
		return requireRow(result, id)
	})
}

// TouchSavedRules updates the advisory last-used timestamp of every rule that
// contributed to a decision.
func (s *Store) TouchSavedRules(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		for _, id := range ids {
			if _, err := w.tx.ExecContext(ctx,
				`UPDATE saved_permission_rules SET last_used_ms = ? WHERE id = ?`, nowMs(), id,
			); err != nil {
				return fmt.Errorf("state: touch saved rule: %w", err)
			}
		}
		return nil
	})
}

func scanSavedRule(row scanner) (*SavedRule, error) {
	var rule SavedRule
	err := row.Scan(&rule.ID, &rule.WorkspaceID, &rule.Action, &rule.Resource,
		&rule.CreatedMs, &rule.CreatedByDeviceID, &rule.LastUsedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: saved rule", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read saved rule: %w", err)
	}
	return &rule, nil
}
