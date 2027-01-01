-- +goose Up
-- +goose NO TRANSACTION
-- Projects (workspaces) gain 0..n roots in workspace_roots and may share a
-- canonical root across different project IDs. SQLite cannot drop a column
-- UNIQUE constraint in place, so workspaces is rebuilt with PRAGMA
-- foreign_keys=OFF around it: child tables keep naming `workspaces` by name
-- and resolve to the rebuilt table, mirroring 0032_session_failed_status.sql.
PRAGMA foreign_keys=OFF;
CREATE TABLE workspaces_rebuilt (
  id          TEXT PRIMARY KEY,
  root        TEXT NOT NULL,           -- canonical primary root, or '' for a 0-root project
  name        TEXT NOT NULL,           -- display name, auto follows first root unless name_custom
  created_ms  INTEGER NOT NULL,
  revision    INTEGER NOT NULL DEFAULT 1,
  name_custom INTEGER NOT NULL DEFAULT 0 CHECK (name_custom IN (0, 1)),
  model       TEXT NOT NULL DEFAULT ''
) STRICT;
INSERT INTO workspaces_rebuilt (id, root, name, created_ms, revision, name_custom, model)
  SELECT id, root, name, created_ms, revision, name_custom, model
  FROM workspaces;
DROP TABLE workspaces;
ALTER TABLE workspaces_rebuilt RENAME TO workspaces;
PRAGMA foreign_keys=ON;

CREATE TABLE workspace_roots (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  root_path    TEXT NOT NULL,          -- canonical absolute directory path
  position     INTEGER NOT NULL,       -- 0-based order of roots in the project
  is_primary   INTEGER NOT NULL DEFAULT 0 CHECK (is_primary IN (0, 1)),
  PRIMARY KEY (workspace_id, root_path)
) STRICT;
CREATE INDEX workspace_roots_root_path ON workspace_roots(root_path);

INSERT INTO workspace_roots (workspace_id, root_path, position, is_primary)
  SELECT id, root, 0, 1 FROM workspaces;

ALTER TABLE worktrees ADD COLUMN source_root TEXT NOT NULL DEFAULT '';

-- +goose Down
-- +goose NO TRANSACTION
ALTER TABLE worktrees DROP COLUMN source_root;
DROP TABLE workspace_roots;
