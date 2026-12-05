package state

import (
	"context"
	"fmt"
)

// DescendantSessionIDs returns every session below sessionID in the session
// tree, deepest first. It returns an empty slice for a leaf. A parent link is
// written once at creation and never changes, so the walk terminates; only a
// hand-corrupted cycle would reach SQLite's recursion limit and fail the
// query.
func (s *Store) DescendantSessionIDs(ctx context.Context, sessionID string) ([]string, error) {
	rows, err := s.Read.QueryContext(ctx, `
		WITH RECURSIVE tree(id, depth) AS (
			SELECT id, depth FROM sessions WHERE parent_id = ?
			UNION ALL
			SELECT child.id, child.depth FROM sessions child JOIN tree ON child.parent_id = tree.id
		)
		SELECT id FROM tree ORDER BY depth DESC, id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: list descendants: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("state: read descendant: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list descendants: %w", err)
	}
	return ids, nil
}

// ActiveChildCount returns how many child sessions of parentID are still
// active: running an execution or holding an unconsumed inbox item. A
// completed child no longer counts, so one parent may spawn four at a time and
// more over its lifetime.
func (s *Store) ActiveChildCount(ctx context.Context, parentID string) (int, error) {
	var count int
	err := s.Read.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sessions child
		WHERE child.parent_id = ?
		  AND (child.status = 'busy' OR EXISTS (
			SELECT 1 FROM inbox_items item
			WHERE item.session_id = child.id AND item.state != 'consumed'
		  ))`, parentID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("state: count active children: %w", err)
	}
	return count, nil
}
