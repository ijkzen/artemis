-- +goose Up
-- +goose NO TRANSACTION
-- The workspace-attachment experiment was withdrawn: a resource read has no
-- session, so its bytes are never stored. Databases that applied 0020 hold a
-- rebuilt attachments table with an optional session_id; this restores the
-- 0005 shape, so the column is required again.
--
-- Session-less rows are the only ones 0020 could have created, and no
-- reference can name them: references are written only by session flows. They
-- go first, then the table is rebuilt — SQLite cannot add a NOT NULL in
-- place. Foreign keys are disabled around the rebuild and re-enabled after:
-- attachment_refs keeps naming `attachments`, which resolves to the rebuilt
-- table by name.
PRAGMA foreign_keys=OFF;
DELETE FROM attachments WHERE session_id IS NULL;
CREATE TABLE attachments_restored (
  id           TEXT PRIMARY KEY,            -- att_
  session_id   TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  filename     TEXT NOT NULL,
  mime         TEXT NOT NULL,
  size         INTEGER NOT NULL,
  sha256       TEXT NOT NULL,               -- lowercase hex digest of the blob
  kind         TEXT NOT NULL
               CHECK (kind IN ('text','image','pdf','directory','binary')),
  width        INTEGER NOT NULL DEFAULT 0,  -- images only
  height       INTEGER NOT NULL DEFAULT 0,  -- images only
  created_ms   INTEGER NOT NULL
) STRICT;
INSERT INTO attachments_restored
  SELECT id, session_id, workspace_id, filename, mime, size, sha256, kind,
         width, height, created_ms
  FROM attachments;
DROP TABLE attachments;
ALTER TABLE attachments_restored RENAME TO attachments;
CREATE INDEX attachments_by_session ON attachments(session_id, created_ms, id);
CREATE INDEX attachments_by_hash ON attachments(sha256);
PRAGMA foreign_keys=ON;
