-- +goose Up
-- One row per (archive content hash, imported session). A session commits in
-- its own transaction together with its import row, so an interrupted import
-- resumes at the first session without a completed row. A completed row makes
-- an identical re-import a no-op instead of a duplicate. The session foreign
-- key cascades: deleting an imported session forgets its provenance.
CREATE TABLE imports (
  content_hash TEXT NOT NULL,              -- SHA-256 of the uploaded archive
  session_id   TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  is_root      INTEGER NOT NULL DEFAULT 0,
  state        TEXT NOT NULL CHECK (state IN ('pending','complete')),
  created_ms   INTEGER NOT NULL,
  updated_ms   INTEGER NOT NULL,
  PRIMARY KEY (content_hash, session_id)
) STRICT;
CREATE INDEX imports_by_session ON imports(session_id, state);
