-- +goose Up
-- Workspaces are administrative rows, not event-sourced: one row per
-- canonical root. Sessions and their events are the event-sourced half; the
-- session row is a projection of its own log.
CREATE TABLE workspaces (
  id         TEXT PRIMARY KEY,            -- ws_
  root       TEXT NOT NULL,               -- canonical absolute path
  name       TEXT NOT NULL,               -- display name, the base name of root
  created_ms INTEGER NOT NULL,
  UNIQUE (root)
) STRICT;

CREATE TABLE sessions (
  id             TEXT PRIMARY KEY,        -- ses_
  workspace_id   TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  directory      TEXT NOT NULL,           -- absolute; the workspace root or a worktree
  title          TEXT NOT NULL DEFAULT '',
  status         TEXT NOT NULL DEFAULT 'idle'
                 CHECK (status IN ('idle','busy')),  -- set by execution events
  next_event_seq INTEGER NOT NULL DEFAULT 1,
  created_ms     INTEGER NOT NULL,
  updated_ms     INTEGER NOT NULL
) STRICT;
CREATE INDEX sessions_by_workspace ON sessions(workspace_id, updated_ms DESC, id DESC);
CREATE INDEX sessions_by_activity ON sessions(updated_ms DESC, id DESC);

-- The per-session append-only event log. Sequence numbers come from
-- sessions.next_event_seq, are monotonic, and are never reused.
CREATE TABLE events (
  id         TEXT PRIMARY KEY,            -- evt_
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  seq        INTEGER NOT NULL,
  type       TEXT NOT NULL,
  version    INTEGER NOT NULL DEFAULT 1,
  created_ms INTEGER NOT NULL,
  data_json  TEXT NOT NULL CHECK (json_valid(data_json)),
  UNIQUE (session_id, seq)
) STRICT;
