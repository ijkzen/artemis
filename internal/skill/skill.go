// Package skill owns the session's active skills.
//
// A skill is listed in the system prefix by identity only. Activation is
// explicit and durable: the skill tool appends session.skill.activated and
// returns the body with the skill's base directory and supporting paths, so
// the body enters the conversation at the tail exactly once.
package skill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// ErrUnknownSkill reports a skill ID that is not in the permitted catalog.
var ErrUnknownSkill = errors.New("skill: unknown skill")

// ErrUnavailable reports a manager with no state store; activation fails
// closed rather than returning a body that is not durable.
var ErrUnavailable = errors.New("skill: activation is unavailable")

// Manager resolves skills for one workspace context and records activation.
type Manager struct {
	store  *state.Store
	skills map[string]definition.Skill
	order  []string
}

// New returns a manager over the permitted skills. Only these skills can be
// looked up or activated.
func New(store *state.Store, skills []definition.Skill) *Manager {
	manager := &Manager{store: store, skills: make(map[string]definition.Skill, len(skills))}
	for _, skill := range skills {
		if _, exists := manager.skills[skill.ID]; !exists {
			manager.order = append(manager.order, skill.ID)
		}
		manager.skills[skill.ID] = skill
	}
	sort.Strings(manager.order)
	return manager
}

// Lookup returns one permitted skill.
func (m *Manager) Lookup(id string) (definition.Skill, bool) {
	skill, ok := m.skills[id]
	return skill, ok
}

// List returns the permitted skills in ID order.
func (m *Manager) List() []definition.Skill {
	out := make([]definition.Skill, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, m.skills[id])
	}
	return out
}

// Activation is the result of one activation.
type Activation struct {
	Skill         definition.Skill
	AlreadyActive bool
}

// Activate records a durable activation and returns the skill. A second
// activation of an already-active skill does not append another event and
// does not repeat the body.
func (m *Manager) Activate(ctx context.Context, sessionID, id string) (*Activation, error) {
	skill, ok := m.Lookup(id)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownSkill, id)
	}
	if m.store == nil {
		return nil, ErrUnavailable
	}
	active, err := m.store.ListSessionSkills(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("skill: read active skills: %w", err)
	}
	for _, entry := range active {
		if entry.SkillID == id {
			return &Activation{Skill: skill, AlreadyActive: true}, nil
		}
	}
	data, err := json.Marshal(&protocol.SessionSkillActivatedData{SkillID: id})
	if err != nil {
		return nil, fmt.Errorf("skill: encode activation: %w", err)
	}
	if _, err := m.store.Append(ctx, sessionID, protocol.EventSessionSkillActivated,
		protocol.EventVersion1, data); err != nil {
		return nil, fmt.Errorf("skill: record activation: %w", err)
	}
	return &Activation{Skill: skill}, nil
}

// Active returns the session's active skill IDs in activation order.
func (m *Manager) Active(ctx context.Context, sessionID string) ([]string, error) {
	if m.store == nil {
		return nil, ErrUnavailable
	}
	rows, err := m.store.ListSessionSkills(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.SkillID
	}
	return out, nil
}
