-- +goose Up
-- Saved "always" approvals. A rule is workspace-scoped and allow-only: it is
-- created by an explicit user reply, never by project configuration, and
-- deleting the row is how it is revoked.
CREATE TABLE saved_permission_rules (
  id                    TEXT PRIMARY KEY,          -- rule_
  workspace_id          TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  action                TEXT NOT NULL,
  resource              TEXT NOT NULL,
  effect                TEXT NOT NULL DEFAULT 'allow' CHECK (effect = 'allow'),
  created_ms            INTEGER NOT NULL,
  created_by_device_id  TEXT,
  last_used_ms          INTEGER,
  UNIQUE (workspace_id, action, resource)
) STRICT;
CREATE INDEX saved_rules_by_workspace ON saved_permission_rules(workspace_id, created_ms, id);
