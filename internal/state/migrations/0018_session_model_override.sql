-- +goose Up
-- A subagent-level model override outranks the agent profile. It is carried by
-- session.model.changed with override=true; a normal session selection leaves
-- this false and ranks below the agent profile.
ALTER TABLE sessions ADD COLUMN model_override INTEGER NOT NULL DEFAULT 0;
