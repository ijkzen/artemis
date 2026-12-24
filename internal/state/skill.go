package state

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// SessionSkill is one active skill activation, projected from its
// session.skill.activated event.
type SessionSkill struct {
	SessionID   string
	SkillID     string
	EventSeq    int64
	ActivatedMs int64
}

// skillProjections registers the durable skill activation shape, so a rebuild
// restores the active set and historical session.revert.committed replay can
// truncate activations at a recorded legacy boundary.
var skillProjections = map[eventKey]projection{
	{protocol.EventSessionSkillActivated, protocol.EventVersion1}: {apply: projectSessionSkillActivated},
}

func init() {
	for key, p := range skillProjections {
		projections[key] = p
	}
}

func projectSessionSkillActivated(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	activated := data.(*protocol.SessionSkillActivatedData)
	if activated.SkillID == "" {
		return fmt.Errorf("state: session.skill.activated without a skill ID")
	}
	// Activation is durable and idempotent: once a skill is active it stays
	// active until compaction or a recorded historical revert event removes
	// it, so the first activation keeps its boundary.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO session_skills (session_id, skill_id, event_seq, activated_ms)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (session_id, skill_id) DO NOTHING`,
		e.SessionID, activated.SkillID, e.Seq, e.CreatedMs,
	)
	if err != nil {
		return fmt.Errorf("insert session skill: %w", err)
	}
	return nil
}

// ListSessionSkills returns the session's active skills in activation order.
func (s *Store) ListSessionSkills(ctx context.Context, sessionID string) ([]SessionSkill, error) {
	rows, err := s.Read.QueryContext(ctx, `
		SELECT session_id, skill_id, event_seq, activated_ms
		FROM session_skills WHERE session_id = ?
		ORDER BY event_seq, skill_id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: list session skills: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var skills []SessionSkill
	for rows.Next() {
		var skill SessionSkill
		if err := rows.Scan(&skill.SessionID, &skill.SkillID, &skill.EventSeq, &skill.ActivatedMs); err != nil {
			return nil, fmt.Errorf("state: read session skill: %w", err)
		}
		skills = append(skills, skill)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list session skills: %w", err)
	}
	return skills, nil
}
