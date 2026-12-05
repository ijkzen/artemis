-- +goose Up
-- Provider reasoning artifacts are durable with the assistant message so a
-- later request can replay them under the same provider and model. The column
-- holds a JSON array; an empty string predates the field or carries none.
ALTER TABLE messages ADD COLUMN reasoning_json TEXT NOT NULL DEFAULT '';
