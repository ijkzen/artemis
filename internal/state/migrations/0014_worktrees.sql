-- +goose Up
-- Artemis-created Git worktrees. A row is the source of truth for one
-- worktree: startup reconciles it against `git worktree list` and the
-- filesystem. state covers in-flight operations so a crash leaves a row the
-- reconciler can report instead of an invisible half-created tree. Removing a
-- session clears its binding; the worktree itself remains until it is deleted.
CREATE TABLE worktrees (
  id           TEXT PRIMARY KEY,             -- wt_
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  session_id   TEXT REFERENCES sessions(id) ON DELETE SET NULL,
  name         TEXT NOT NULL,                -- slug used for the branch and path
  path         TEXT NOT NULL,                -- absolute, outside the workspace root
  branch       TEXT NOT NULL,                -- artemis/<slug>
  base_ref     TEXT NOT NULL DEFAULT '',     -- resolved commit the tree was created from
  state        TEXT NOT NULL CHECK (state IN ('creating','ready','removing')),
  created_ms   INTEGER NOT NULL,
  removed_ms   INTEGER,
  UNIQUE (path),
  UNIQUE (workspace_id, branch)
) STRICT;
CREATE INDEX worktrees_by_workspace ON worktrees(workspace_id, created_ms, id);
CREATE UNIQUE INDEX worktrees_one_session ON worktrees(session_id) WHERE session_id IS NOT NULL;
