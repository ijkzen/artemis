-- +goose Up
-- Self-reported device model/marketing name and a flag distinguishing a manual
-- rename from the automatic pairing name. Existing rows default name_custom=0 so
-- upgraded clients show their refreshed model instead of a stale auto label.
ALTER TABLE devices ADD COLUMN model TEXT NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN name_custom INTEGER NOT NULL DEFAULT 0 CHECK (name_custom IN (0, 1));

-- +goose Down
ALTER TABLE devices DROP COLUMN name_custom;
ALTER TABLE devices DROP COLUMN model;
