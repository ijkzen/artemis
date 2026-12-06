-- +goose Up
-- Paired devices and their single-use pairing codes.
--
-- A device carries the SHA-256 hash of its bearer token; the value itself
-- never reaches the database and is returned exactly once at pairing.
-- Revocation is a state, not a deletion: the row remains for the device list
-- while its token hash is discarded, so the token can never authenticate
-- again.
CREATE TABLE devices (
  id          TEXT PRIMARY KEY,  -- dev_
  name        TEXT NOT NULL,
  token_hash  TEXT NOT NULL,     -- lowercase hex SHA-256 of the token
  created_ms  INTEGER NOT NULL,
  revoked_ms  INTEGER,
  CHECK (revoked_ms IS NULL OR token_hash = '')
) STRICT;
CREATE INDEX devices_by_created ON devices(created_ms, id);

-- Pairing codes, one row per minted code. The hash is the key: the clear code
-- exists only in the mint response and the QR payload. used_ms marks the
-- atomic single-use claim; expired and consumed rows are swept on issue.
CREATE TABLE pairing_codes (
  hash        TEXT PRIMARY KEY,  -- lowercase hex SHA-256 of the code
  minted_by   TEXT,              -- dev_ of the minting device; NULL for local access
  created_ms  INTEGER NOT NULL,
  expires_ms  INTEGER NOT NULL,
  used_ms     INTEGER
) STRICT;
CREATE INDEX pairing_codes_by_minter ON pairing_codes(minted_by, expires_ms);
CREATE INDEX pairing_codes_by_created ON pairing_codes(created_ms);
