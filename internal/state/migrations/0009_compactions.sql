-- +goose Up
-- Compaction records. Each row is the projection of one session.compacted
-- event: the durable summary that replaces every message before
-- first_kept_message_id for later model requests. The full conversation stays
-- in the messages projection and the event log, so the transcript can show the
-- complete history around the compaction marker.
CREATE TABLE compactions (
  id                            TEXT PRIMARY KEY,  -- cmp_
  session_id                    TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  agent                         TEXT NOT NULL,     -- hidden profile, e.g. compaction
  trigger                       TEXT NOT NULL
                                CHECK (trigger IN ('auto','overflow','manual')),
  summary                       TEXT NOT NULL,
  first_kept_message_id         TEXT NOT NULL,     -- msg_ the kept window starts at
  summarized_through_message_id TEXT NOT NULL,     -- newest replaced msg_
  before_tokens                 INTEGER NOT NULL,
  after_tokens                  INTEGER NOT NULL,
  created_ms                    INTEGER NOT NULL
) STRICT;
CREATE INDEX compactions_by_session ON compactions(session_id, created_ms, id);
