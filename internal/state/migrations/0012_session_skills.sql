-- +goose Up
-- Active skill activations per session. Each row is the projection of one
-- session.skill.activated event; a revert deletes the rows whose event is
-- after its boundary, so the active-skill set matches the truncated history.
CREATE TABLE session_skills (
  session_id   TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  skill_id     TEXT NOT NULL,
  event_seq    INTEGER NOT NULL,
  activated_ms INTEGER NOT NULL,
  PRIMARY KEY (session_id, skill_id)
) STRICT;
CREATE INDEX session_skills_by_seq ON session_skills(session_id, event_seq);
