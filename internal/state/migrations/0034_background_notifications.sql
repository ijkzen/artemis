-- +goose Up
-- Recoverable background notifications (OpenCode V2 job.ts Background marker):
-- one durable row per background shell or subagent completion notification
-- that has not been admitted to its target session's inbox yet. Rows live
-- outside the session event projections and are written before background
-- work starts, updated as it settles, and deleted in the same transaction
-- that durably admits the notification (whose message/item ID is the
-- notification_id). Session deletion drops rows by foreign-key cascade.
CREATE TABLE background_notifications (
  notification_id TEXT PRIMARY KEY,
  job_id          TEXT NOT NULL,
  kind            TEXT NOT NULL CHECK (kind IN ('shell', 'subagent')),
  session_id      TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  parent_id       TEXT REFERENCES sessions(id) ON DELETE CASCADE,
  child_id        TEXT REFERENCES sessions(id) ON DELETE CASCADE,
  agent           TEXT NOT NULL DEFAULT '',
  command         TEXT NOT NULL DEFAULT '',
  description     TEXT NOT NULL DEFAULT '',
  status          TEXT NOT NULL CHECK (status IN ('running', 'completed', 'error', 'cancelled')),
  output          TEXT NOT NULL DEFAULT '',
  error           TEXT NOT NULL DEFAULT '',
  created_ms      INTEGER NOT NULL,
  updated_ms      INTEGER NOT NULL
) STRICT;

CREATE INDEX background_notifications_session_idx ON background_notifications(session_id);
CREATE INDEX background_notifications_parent_idx ON background_notifications(parent_id);
CREATE INDEX background_notifications_child_idx ON background_notifications(child_id);

-- +goose Down
DROP TABLE background_notifications;
