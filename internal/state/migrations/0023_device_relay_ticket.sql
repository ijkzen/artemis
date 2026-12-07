-- +goose Up
-- The long-lived relay ticket hash of a paired device.
--
-- A device paired over the relay carries a device ticket the relay accepts
-- for streams to this server. The server stores only the SHA-256 hex of the
-- ticket, next to the device token hash it already keeps; the clear value
-- exists once, in the claim response. Revocation discards it with the token
-- hash, so the grant can never be re-registered from the database.
ALTER TABLE devices ADD COLUMN relay_ticket_hash TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE devices DROP COLUMN relay_ticket_hash;
