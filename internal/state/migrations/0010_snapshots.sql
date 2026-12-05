-- +goose Up
-- Step snapshots and staged reverts. A snapshot row is the projection of the
-- snapshot metadata a step.started or step.ended event carries; the Git tree
-- itself lives in the per-directory snapshot object database outside SQLite.
-- A revert_original row is administrative: it exists only while a revert is
-- staged and pins the pre-revert files.
CREATE TABLE snapshots (
  id          TEXT PRIMARY KEY,            -- snp_
  session_id  TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  step        INTEGER NOT NULL,
  kind        TEXT NOT NULL CHECK (kind IN ('step_start','step_end','revert_original')),
  tree_id     TEXT NOT NULL,               -- Git tree in the snapshot object DB
  message_ord INTEGER NOT NULL,            -- messages kept at the boundary
  event_seq   INTEGER NOT NULL,            -- step event sequence; 0 for revert_original
  files_json  TEXT NOT NULL CHECK (json_valid(files_json)),
  created_ms  INTEGER NOT NULL
) STRICT;
CREATE INDEX snapshots_by_session ON snapshots(session_id, created_ms, id);
CREATE INDEX snapshots_by_tree ON snapshots(tree_id);

-- A staged revert's file plan and boundary. It is administrative, like a
-- workspace: the durable session.revert.committed event is the source of
-- truth for the truncation, and a crash re-runs the stage from this JSON.
ALTER TABLE sessions ADD COLUMN revert_json TEXT CHECK (revert_json IS NULL OR json_valid(revert_json));
