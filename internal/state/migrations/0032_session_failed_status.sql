-- +goose Up
-- +goose NO TRANSACTION
-- A failed execution leaves its session failed: the row keeps a failed
-- marker the way the reference shell keeps an errored task marked, until
-- the next execution opens. SQLite cannot widen a CHECK in place, so the
-- sessions table is rebuilt with the widened enum — foreign keys are
-- disabled around the rebuild and re-enabled after: events, attachments,
-- and session_unread keep naming `sessions`, which resolves to the rebuilt
-- table by name.
PRAGMA foreign_keys=OFF;
CREATE TABLE sessions_widened (
  id             TEXT PRIMARY KEY,        -- ses_
  workspace_id   TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  parent_id      TEXT REFERENCES sessions(id) ON DELETE CASCADE,
  directory      TEXT NOT NULL,           -- absolute; the workspace root or a worktree
  title          TEXT NOT NULL DEFAULT '',
  agent_id       TEXT NOT NULL DEFAULT 'build',
  depth          INTEGER NOT NULL DEFAULT 0,
  status         TEXT NOT NULL DEFAULT 'idle'
                 CHECK (status IN ('idle','busy','failed')),  -- set by execution events
  next_event_seq INTEGER NOT NULL DEFAULT 1,
  created_ms     INTEGER NOT NULL,
  updated_ms     INTEGER NOT NULL,
  model          TEXT NOT NULL DEFAULT '',
  model_override INTEGER NOT NULL DEFAULT 0,
  inbox_paused   INTEGER NOT NULL DEFAULT 0,
  inbox_pause_reason TEXT NOT NULL DEFAULT '',
  revert_json    TEXT CHECK (revert_json IS NULL OR json_valid(revert_json))
) STRICT;
INSERT INTO sessions_widened
  SELECT id, workspace_id, parent_id, directory, title, agent_id, depth, status,
         next_event_seq, created_ms, updated_ms, model, model_override,
         inbox_paused, inbox_pause_reason, revert_json
  FROM sessions;
DROP TABLE sessions;
ALTER TABLE sessions_widened RENAME TO sessions;
CREATE INDEX sessions_by_workspace ON sessions(workspace_id, updated_ms DESC, id DESC);
CREATE INDEX sessions_by_activity ON sessions(updated_ms DESC, id DESC);
CREATE INDEX sessions_by_parent ON sessions(parent_id);
PRAGMA foreign_keys=ON;

-- +goose Down
-- +goose NO TRANSACTION
-- A failed session reads as idle again before the enum narrows back.
UPDATE sessions SET status = 'idle' WHERE status = 'failed';
