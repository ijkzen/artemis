-- +goose Up
-- Child sessions (subagents). A child session is a normal session whose
-- parent_id names the session that spawned it; depth records its distance from
-- the root so the runtime enforces the subagent depth limit without walking
-- the tree, and agent_id names the profile the session runs.
--
-- SQLite requires a column added with a REFERENCES clause to default to NULL,
-- so root sessions leave parent_id NULL. Deleting a parent deletes its subtree:
-- completed child sessions remain after an interrupt, but a deleted parent
-- takes its tree with it.
ALTER TABLE sessions ADD COLUMN parent_id TEXT REFERENCES sessions(id) ON DELETE CASCADE;
ALTER TABLE sessions ADD COLUMN depth INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN agent_id TEXT NOT NULL DEFAULT 'build';
CREATE INDEX sessions_by_parent ON sessions(parent_id);
