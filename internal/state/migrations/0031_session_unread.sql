-- +goose Up
-- Per-session unread markers. Unread is organizational shell state, not a
-- session fact: it lives outside the event log the way the workspace,
-- attachment, and saved-rule tables do, so a fork, revert, or import never
-- replays it and a deleted session drops it by cascade. A row present is
-- unread, no row is read, and every write moves the marker forward so two
-- clients racing the same completion converge on one marker.
CREATE TABLE session_unread (
  session_id TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
  unread_at  INTEGER NOT NULL
) STRICT;

-- +goose Down
DROP TABLE session_unread;
