-- +goose Up
-- Project-owned kanban boards and cards (docs/spec/kanban.md). Names are plain
-- display labels (not unique, no version field). Row state is authoritative;
-- transient kanban.changed events invalidate clients after commit.
CREATE TABLE kanban_boards (
  id             TEXT PRIMARY KEY,
  workspace_id   TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  name           TEXT NOT NULL CHECK (length(name) > 0),
  archived_at    INTEGER,
  revision       INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
  cards_revision INTEGER NOT NULL DEFAULT 1 CHECK (cards_revision > 0),
  created_ms     INTEGER NOT NULL,
  updated_ms     INTEGER NOT NULL
) STRICT;
CREATE INDEX kanban_boards_active_list
  ON kanban_boards(workspace_id, created_ms, id) WHERE archived_at IS NULL;
CREATE INDEX kanban_boards_all_list
  ON kanban_boards(workspace_id, created_ms, id);

CREATE TABLE kanban_cards (
  id         TEXT PRIMARY KEY,
  board_id   TEXT NOT NULL REFERENCES kanban_boards(id) ON DELETE CASCADE,
  status     TEXT NOT NULL CHECK (status IN ('todo', 'doing', 'done')),
  title      TEXT NOT NULL CHECK (length(title) > 0),
  notes      TEXT NOT NULL DEFAULT '',
  position   TEXT NOT NULL COLLATE BINARY,
  revision   INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
  created_ms INTEGER NOT NULL,
  updated_ms INTEGER NOT NULL
) STRICT;
CREATE INDEX kanban_cards_column_order
  ON kanban_cards(board_id, status, position, id);

-- +goose Down
DROP TABLE kanban_cards;
DROP TABLE kanban_boards;
