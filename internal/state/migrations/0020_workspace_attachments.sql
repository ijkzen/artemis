-- +goose Up
-- +goose NO TRANSACTION
-- An MCP resource read is workspace-scoped: the read happens without a
-- session, but its larger or binary content is still stored as an attachment
-- behind an attachment ID. session_id becomes optional; a row with NULL
-- names only its workspace, is swept with the other unreferenced uploads,
-- and is never exported, because no session carries it.
--
-- SQLite cannot drop a NOT NULL in place, so the table is rebuilt. Foreign
-- keys are disabled around the rebuild and re-enabled after: attachment_refs
-- keeps naming `attachments`, which resolves to the rebuilt table by name.
PRAGMA foreign_keys=OFF;
CREATE TABLE attachments_rebuilt (
  id           TEXT PRIMARY KEY,            -- att_
  session_id   TEXT REFERENCES sessions(id) ON DELETE CASCADE,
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
INSERT INTO attachments_rebuilt
  SELECT id, session_id, workspace_id, filename, mime, size, sha256, kind,
         width, height, created_ms
  FROM attachments;
DROP TABLE attachments;
ALTER TABLE attachments_rebuilt RENAME TO attachments;
CREATE INDEX attachments_by_session ON attachments(session_id, created_ms, id);
CREATE INDEX attachments_by_hash ON attachments(sha256);
PRAGMA foreign_keys=ON;
