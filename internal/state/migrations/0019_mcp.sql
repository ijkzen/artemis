-- +goose Up
-- MCP trust anchors. Both tables are workspace-scoped and deliberately never
-- exported or imported: they record what this machine's user approved, so an
-- archive from another server must not carry an approval with it.
--
-- mcp_server_approvals records the explicit enable of a project-declared
-- server together with the hash of the command or URL it was shown for. An
-- edited command or URL changes the hash and the server waits for a fresh
-- enable.
CREATE TABLE mcp_server_approvals (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  server       TEXT NOT NULL,
  target_hash  TEXT NOT NULL,
  approved_ms  INTEGER NOT NULL,
  PRIMARY KEY (workspace_id, server)
) STRICT;

-- mcp_tool_pins records the hash of one tool's model-visible definition.
-- approved_ms is when the user last approved it; changed_ms is when a server
-- first advertised a different hash. While changed_ms > approved_ms the saved
-- approval is bypassed and the next call asks again.
CREATE TABLE mcp_tool_pins (
  workspace_id    TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  server          TEXT NOT NULL,
  tool            TEXT NOT NULL,
  definition_hash TEXT NOT NULL,
  approved_ms     INTEGER NOT NULL DEFAULT 0,
  changed_ms      INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (workspace_id, server, tool)
) STRICT;
