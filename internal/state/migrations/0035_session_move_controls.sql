-- +goose Up
-- Durable session move controls (OpenCode V2 session/move.ts): a move requested
-- while a session is running waits outside the event projections until the
-- runner reaches a safe Step boundary. Session deletion cascades rows away.
CREATE TABLE session_move_controls (
  session_id  TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
  directory   TEXT NOT NULL,
  worktree_id TEXT NOT NULL DEFAULT '',
  created_ms  INTEGER NOT NULL
) STRICT;

CREATE INDEX session_move_controls_created_idx ON session_move_controls(created_ms, session_id);

-- +goose Down
DROP TABLE session_move_controls;
