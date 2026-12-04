-- +goose Up
-- Server-wide key/value metadata: identity, first-run facts, and settings that
-- are not workspace-scoped. Conversation state lands in later migrations.
CREATE TABLE server_meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
) STRICT;
