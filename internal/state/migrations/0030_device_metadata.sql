-- +goose Up
-- The display-only facts a client reports about itself: once at pairing and
-- refreshed on every reconnect through the device update route.
--
-- The server stores them trimmed and length-capped; they never carry
-- authority. Columns default to empty because older clients never report
-- them and a device that has not refreshed yet shows plain.
ALTER TABLE devices ADD COLUMN os TEXT NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN os_version TEXT NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN arch TEXT NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN hostname TEXT NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN app_version TEXT NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN client_kind TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE devices DROP COLUMN client_kind;
ALTER TABLE devices DROP COLUMN app_version;
ALTER TABLE devices DROP COLUMN hostname;
ALTER TABLE devices DROP COLUMN arch;
ALTER TABLE devices DROP COLUMN os_version;
ALTER TABLE devices DROP COLUMN os;
