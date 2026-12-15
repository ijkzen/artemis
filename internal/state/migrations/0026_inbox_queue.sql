-- +goose Up
-- Queue management: an explicit order among a session's pending items (a
-- projection of inbox.reordered and inbox.promoted) and a session-level
-- pause with its reason (a projection of inbox.paused and inbox.resumed).
-- The defaults keep pre-migration rows reading exactly as before.
ALTER TABLE inbox_items ADD COLUMN ord INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN inbox_paused INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN inbox_pause_reason TEXT NOT NULL DEFAULT '';
