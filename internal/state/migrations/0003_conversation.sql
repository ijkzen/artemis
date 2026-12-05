-- +goose Up
-- Conversation projections: messages, the durable inbox, and executions are
-- rebuilt from the session event log. There is no step or tool-call table;
-- those boundaries live only in the log.
CREATE TABLE messages (
  id                 TEXT PRIMARY KEY,        -- msg_
  session_id         TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  role               TEXT NOT NULL CHECK (role IN ('user','assistant')),
  text               TEXT NOT NULL DEFAULT '',
  status             TEXT NOT NULL CHECK (status IN ('complete','streaming')),
  step               INTEGER NOT NULL DEFAULT 0,
  input_tokens       INTEGER NOT NULL DEFAULT 0,
  output_tokens      INTEGER NOT NULL DEFAULT 0,
  reasoning_tokens   INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  usage_reported     INTEGER NOT NULL DEFAULT 0,
  created_ms         INTEGER NOT NULL,
  updated_ms         INTEGER NOT NULL
) STRICT;
CREATE INDEX messages_by_session ON messages(session_id, created_ms, id);

-- An inbox item is the admitted user message; id and message_id are the same
-- msg_ ID. Consumed rows are retained so an idempotent retry can be answered.
CREATE TABLE inbox_items (
  id           TEXT PRIMARY KEY,             -- msg_ of the admitted prompt
  session_id   TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  message_id   TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
  delivery     TEXT NOT NULL CHECK (delivery IN ('steer','queue')),
  state        TEXT NOT NULL CHECK (state IN ('pending','delivering','consumed')),
  execution_id TEXT,                         -- the execution that delivered it
  created_ms   INTEGER NOT NULL
) STRICT;
CREATE INDEX inbox_by_session ON inbox_items(session_id, created_ms, id);
CREATE INDEX inbox_open ON inbox_items(session_id) WHERE state != 'consumed';

-- One row per busy period. The unique partial index enforces at most one open
-- execution per session.
CREATE TABLE executions (
  id         TEXT PRIMARY KEY,                -- evt_ of execution.started
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  status     TEXT NOT NULL CHECK (status IN ('running','succeeded','failed','interrupted')),
  reason     TEXT,                            -- interrupt reason
  code       TEXT,                            -- failure code
  message    TEXT,                            -- redacted failure message
  started_ms INTEGER NOT NULL,
  ended_ms   INTEGER
) STRICT;
CREATE INDEX executions_by_session ON executions(session_id, started_ms DESC, id DESC);
CREATE UNIQUE INDEX executions_one_open ON executions(session_id) WHERE status = 'running';
