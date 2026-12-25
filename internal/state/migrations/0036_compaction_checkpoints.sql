-- +goose Up
-- V2 text-summary checkpoints: compaction rows have a lifecycle status, store
-- the serialized recent context and cumulative summary-call usage, and keep
-- their opening event sequence as the checkpoint boundary. Legacy rows stay
-- readable in structured mode; existing conversation rows are never deleted.
ALTER TABLE compactions ADD COLUMN status TEXT NOT NULL DEFAULT 'completed';
ALTER TABLE compactions ADD COLUMN recent TEXT NOT NULL DEFAULT '';
ALTER TABLE compactions ADD COLUMN model TEXT NOT NULL DEFAULT '';
ALTER TABLE compactions ADD COLUMN mode TEXT NOT NULL DEFAULT 'structured';
ALTER TABLE compactions ADD COLUMN input_id TEXT NOT NULL DEFAULT '';
ALTER TABLE compactions ADD COLUMN error_code TEXT NOT NULL DEFAULT '';
ALTER TABLE compactions ADD COLUMN error_message TEXT NOT NULL DEFAULT '';
ALTER TABLE compactions ADD COLUMN start_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE compactions ADD COLUMN through_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE compactions ADD COLUMN usage_json TEXT NOT NULL DEFAULT '';
ALTER TABLE compactions ADD COLUMN completed_ms INTEGER NOT NULL DEFAULT 0;

UPDATE compactions SET completed_ms = created_ms WHERE completed_ms = 0;
UPDATE compactions SET start_seq = COALESCE((
  SELECT e.seq FROM events e
  WHERE e.session_id = compactions.session_id
    AND e.type = 'session.compacted'
    AND json_extract(e.data_json, '$.compactionID') = compactions.id
  ORDER BY e.seq DESC LIMIT 1
), 0) WHERE start_seq = 0;

CREATE INDEX compactions_status_seq ON compactions(session_id, status, start_seq);

CREATE TABLE session_compaction_controls (
  id           TEXT PRIMARY KEY, -- cmp_ (also the compaction row ID)
  session_id   TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  state        TEXT NOT NULL CHECK (state IN ('pending', 'running', 'completed', 'failed')),
  created_ms   INTEGER NOT NULL,
  finished_ms  INTEGER NOT NULL DEFAULT 0,
  error_code   TEXT NOT NULL DEFAULT '',
  error_message TEXT NOT NULL DEFAULT ''
) STRICT;

CREATE UNIQUE INDEX session_compaction_controls_active
  ON session_compaction_controls(session_id) WHERE state IN ('pending', 'running');
CREATE INDEX session_compaction_controls_pending
  ON session_compaction_controls(session_id, state, created_ms, id);

-- +goose Down
DROP TABLE session_compaction_controls;
DROP INDEX compactions_status_seq;
ALTER TABLE compactions DROP COLUMN status;
ALTER TABLE compactions DROP COLUMN recent;
ALTER TABLE compactions DROP COLUMN model;
ALTER TABLE compactions DROP COLUMN mode;
ALTER TABLE compactions DROP COLUMN input_id;
ALTER TABLE compactions DROP COLUMN error_code;
ALTER TABLE compactions DROP COLUMN error_message;
ALTER TABLE compactions DROP COLUMN start_seq;
ALTER TABLE compactions DROP COLUMN through_seq;
ALTER TABLE compactions DROP COLUMN usage_json;
ALTER TABLE compactions DROP COLUMN completed_ms;
