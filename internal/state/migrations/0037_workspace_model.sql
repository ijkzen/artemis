-- +goose Up
-- The project's last manually chosen model + thought-level pair, written as
-- provider/model or provider/model#variant ('' when never manually chosen).
-- Organizational workspace state outside the session event log: it seeds a new
-- session's initial session.model at creation and never rewrites an existing
-- session's pair.
ALTER TABLE workspaces ADD COLUMN model TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE workspaces DROP COLUMN model;
