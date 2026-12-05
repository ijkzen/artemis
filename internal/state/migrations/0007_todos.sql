-- +goose Up
-- The ordered session todo list. It is a projection of session.todo.updated:
-- each event carries the full list, so applying one replaces the session's
-- rows. Cancelled items stay in the table; the UI collapses them, never drops
-- them. There is no separate todo-update table: the event log is the source of
-- truth.
CREATE TABLE todos (
  id         TEXT PRIMARY KEY,            -- todo_
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  position   INTEGER NOT NULL,            -- 0-based index in the list
  content    TEXT NOT NULL,
  status     TEXT NOT NULL
             CHECK (status IN ('pending','in_progress','completed','cancelled')),
  updated_ms INTEGER NOT NULL,
  UNIQUE (session_id, position)
) STRICT;
CREATE INDEX todos_by_session ON todos(session_id, position);
