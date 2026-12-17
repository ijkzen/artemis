-- +goose Up
-- A scheduled task created from a session stays bound to that session: its
-- runs deliver the prompt back into the same conversation instead of opening
-- a new session each time.
ALTER TABLE automations ADD COLUMN target_session_id TEXT;

-- +goose Down
ALTER TABLE automations DROP COLUMN target_session_id;
