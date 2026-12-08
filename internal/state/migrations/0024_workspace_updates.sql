-- +goose Up
ALTER TABLE workspaces ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
ALTER TABLE workspaces ADD COLUMN name_custom INTEGER NOT NULL DEFAULT 0 CHECK (name_custom IN (0, 1));
