-- +goose Up
-- +goose NO TRANSACTION
-- Detached managed worktrees and session worktree bindings. A detached
-- worktree has branch = '' (it never owns a branch), so the old
-- UNIQUE(workspace_id, branch) constraint cannot apply. Foreign keys are
-- disabled around the table rebuild and re-enabled afterwards, the same
-- way migration 0032 rebuilt sessions.
PRAGMA foreign_keys=OFF;
CREATE TABLE worktrees_detached (
  id           TEXT PRIMARY KEY,             -- wt_
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  session_id   TEXT REFERENCES sessions(id) ON DELETE SET NULL,
  name         TEXT NOT NULL,                -- slug used for the checkout path
  path         TEXT NOT NULL,                -- absolute checkout root, outside the workspace root
  branch       TEXT NOT NULL DEFAULT '',     -- '' for detached HEAD; never a pre-created branch
  base_ref     TEXT NOT NULL DEFAULT '',     -- resolved commit the tree was created from
  rel_cwd      TEXT NOT NULL DEFAULT '',     -- session cwd relative to the checkout root (monorepo subdir)
  state        TEXT NOT NULL CHECK (state IN ('creating','ready','removing')),
  created_ms   INTEGER NOT NULL,
  removed_ms   INTEGER,
  UNIQUE (path)
) STRICT;
INSERT INTO worktrees_detached
  SELECT id, workspace_id, session_id, name, path, branch, base_ref, '', state, created_ms, removed_ms
  FROM worktrees;
DROP TABLE worktrees;
ALTER TABLE worktrees_detached RENAME TO worktrees;
CREATE INDEX worktrees_by_workspace ON worktrees(workspace_id, created_ms, id);
CREATE UNIQUE INDEX worktrees_one_session ON worktrees(session_id) WHERE session_id IS NOT NULL;
PRAGMA foreign_keys=ON;

-- A session created directly in a worktree records the checkout root here.
-- Deliberately a plain column without a foreign key: when the worktree row
-- is later removed, sessions still remember which worktree root their cwd
-- belonged to, which drives the missing-directory read-only protection.
ALTER TABLE sessions ADD COLUMN worktree_root TEXT;
CREATE INDEX sessions_by_worktree_root ON sessions(worktree_root) WHERE worktree_root IS NOT NULL;

-- Timeline marker for a session's worktree creation. Projected from the
-- durable worktree.session.created event and never written to messages, so
-- it renders in every client yet never enters model context.
CREATE TABLE session_worktree_markers (
  session_id    TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  seq           INTEGER NOT NULL,
  worktree_path TEXT NOT NULL,
  sha           TEXT NOT NULL DEFAULT '',
  ref           TEXT NOT NULL DEFAULT '',
  output        TEXT NOT NULL DEFAULT '',
  copied_files  INTEGER NOT NULL DEFAULT 0,
  created_ms    INTEGER NOT NULL,
  PRIMARY KEY (session_id, seq)
) STRICT;

-- +goose Down
-- +goose NO TRANSACTION
DROP TABLE session_worktree_markers;
DROP INDEX sessions_by_worktree_root;
ALTER TABLE sessions DROP COLUMN worktree_root;
PRAGMA foreign_keys=OFF;
CREATE TABLE worktrees_branch_scoped (
  id           TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  session_id   TEXT REFERENCES sessions(id) ON DELETE SET NULL,
  name         TEXT NOT NULL,
  path         TEXT NOT NULL,
  branch       TEXT NOT NULL,
  base_ref     TEXT NOT NULL DEFAULT '',
  state        TEXT NOT NULL CHECK (state IN ('creating','ready','removing')),
  created_ms   INTEGER NOT NULL,
  removed_ms   INTEGER,
  UNIQUE (path),
  UNIQUE (workspace_id, branch)
) STRICT;
UPDATE worktrees SET branch = 'artemis/' || name WHERE branch = '';
INSERT INTO worktrees_branch_scoped
  SELECT id, workspace_id, session_id, name, path, branch, base_ref, state, created_ms, removed_ms
  FROM worktrees;
DROP TABLE worktrees;
ALTER TABLE worktrees_branch_scoped RENAME TO worktrees;
CREATE INDEX worktrees_by_workspace ON worktrees(workspace_id, created_ms, id);
CREATE UNIQUE INDEX worktrees_one_session ON worktrees(session_id) WHERE session_id IS NOT NULL;
PRAGMA foreign_keys=ON;
