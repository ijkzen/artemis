-- +goose Up
-- The command whose expansion became a prompt travels with the message: the
-- transcript's command badge reads it after the inbox item is consumed and
-- gone. The default keeps pre-migration rows reading exactly as before.
ALTER TABLE messages ADD COLUMN source TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE messages DROP COLUMN source;
