-- +goose Up
-- The origin of an inbox item. A user prompt has no source; a background job
-- completion carries {type: "job", id: job_…}. Expand-only: old rows and old
-- readers treat both columns as optional.
ALTER TABLE inbox_items ADD COLUMN source_type TEXT;
ALTER TABLE inbox_items ADD COLUMN source_id TEXT;
