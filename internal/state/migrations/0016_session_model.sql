-- +goose Up
-- A session's durable model selection, written as provider/model#variant.
-- The column is a projection of session.model.changed; an empty value keeps
-- resolution falling through to the agent profile, config default, and the
-- newest available model.
ALTER TABLE sessions ADD COLUMN model TEXT NOT NULL DEFAULT '';
