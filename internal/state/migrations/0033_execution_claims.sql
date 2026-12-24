-- +goose Up
-- Execution claims (OpenCode V2): durable write-ahead intent that a session's
-- execution turn is in flight. Unlike session status or open execution rows,
-- a claim is not an event projection: a graceful shutdown terminal event keeps
-- the claim so the next server start resumes the turn. Claim rows live outside
-- sessions so claim bookkeeping never moves updated_ms, fork/import never copy
-- them, and session deletion drops them by foreign-key cascade.
CREATE TABLE session_execution_claims (
  session_id      TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
  claimed_ms      INTEGER NOT NULL,
  resume_attempts INTEGER NOT NULL DEFAULT 0
) STRICT;

-- +goose Down
DROP TABLE session_execution_claims;
