-- +goose Up
-- Provider and MCP credentials.
--
-- The value is plaintext by decision (ADR-0013): the database file is 0600
-- inside the 0700 state directory, and the server never copies a value into
-- events, exports, logs, notifications, or a child environment. The scope
-- matches the credential API's namespaces; the server owns every row, so a
-- project config can never write one.
CREATE TABLE credentials (
  scope      TEXT NOT NULL CHECK (scope IN ('providers', 'mcp')),
  id         TEXT NOT NULL,
  value      TEXT NOT NULL,
  created_ms INTEGER NOT NULL,
  updated_ms INTEGER NOT NULL,
  PRIMARY KEY (scope, id)
) STRICT;
