-- +goose Up
-- Usage provenance and advisory cost survive with the message. Counts stay
-- zero when the provider reports none; usage_source is then "unavailable".
ALTER TABLE messages ADD COLUMN total_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE messages ADD COLUMN non_cached_input_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE messages ADD COLUMN cost_usd TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN usage_source TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN provider_id TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN model_id TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN variant TEXT NOT NULL DEFAULT '';
