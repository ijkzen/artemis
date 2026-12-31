package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/ijkzen/artemis/protocol"
)

// Pairing-code claim failures. The store distinguishes them so the pairing
// service can map each to its own wire error without re-querying.
var (
	// ErrPairingCodeUnknown reports a claim of a hash this server never minted.
	ErrPairingCodeUnknown = errors.New("state: pairing code is unknown")
	// ErrPairingCodeUsed reports the second claim of a single-use code.
	ErrPairingCodeUsed = errors.New("state: pairing code is already used")
	// ErrPairingCodeExpired reports a claim after the code expired.
	ErrPairingCodeExpired = errors.New("state: pairing code is expired")
)

// pairingCodeSweepWindow is how long consumed and expired code rows remain
// for audit before the next insert sweeps them.
const pairingCodeSweepWindow = 60 * 60 * 1000 // 1 hour in ms

// Device is one paired client identity. TokenHash is the SHA-256 hex of the
// device's bearer token; the value never reaches the database. RelayTicketHash
// is the SHA-256 hex of the device's long-lived relay ticket, empty for a
// device paired over a direct link. A revoked device keeps its row for the
// device list, but both hashes are discarded so neither credential can ever
// authenticate again.
type Device struct {
	ID              string
	Name            string
	NameCustom      bool
	TokenHash       string
	RelayTicketHash string
	CreatedMs       int64
	RevokedMs       int64 // 0 when active
	// Metadata is the display-only facts the client reported about itself.
	// The zero value means the device has not reported any yet.
	Metadata DeviceMetadata
}

// DeviceMetadata is what a client reports about itself: once at pairing and
// refreshed on every reconnect. The store keeps the values trimmed and
// length-capped; they are display facts and never carry authority.
type DeviceMetadata struct {
	Os         string
	OsVersion  string
	Arch       string
	Hostname   string
	Model      string
	AppVersion string
	ClientKind string
}

const deviceSelect = `
	SELECT id, name, token_hash, relay_ticket_hash, created_ms, COALESCE(revoked_ms, 0),
		os, os_version, arch, hostname, app_version, client_kind, model, name_custom
	FROM devices`

// CreateDevice enrolls one device with the hash of its token. The caller
// generated the token and returned it to the device; the hash is all the
// server keeps.
func (s *Store) CreateDevice(ctx context.Context, name, tokenHash string) (*Device, error) {
	var device Device
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		device = Device{
			ID:        protocol.NewID(protocol.PrefixDevice),
			Name:      name,
			TokenHash: tokenHash,
			CreatedMs: nowMs(),
		}
		_, err := w.tx.ExecContext(ctx, `
			INSERT INTO devices (id, name, token_hash, created_ms)
			VALUES (?, ?, ?, ?)`,
			device.ID, device.Name, device.TokenHash, device.CreatedMs)
		if err != nil {
			return fmt.Errorf("state: create device: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &device, nil
}

// ListDevices returns every device, active and revoked, in creation order.
func (s *Store) ListDevices(ctx context.Context) ([]Device, error) {
	rows, err := s.Read.QueryContext(ctx, deviceSelect+`
		ORDER BY created_ms, id`)
	if err != nil {
		return nil, fmt.Errorf("state: list devices: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var devices []Device
	for rows.Next() {
		device, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		devices = append(devices, *device)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list devices: %w", err)
	}
	return devices, nil
}

// CountActiveDevices reports how many devices are enrolled and not revoked.
func (s *Store) CountActiveDevices(ctx context.Context) (int, error) {
	var count int
	err := s.Read.QueryRowContext(ctx,
		`SELECT count(*) FROM devices WHERE revoked_ms IS NULL`,
	).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("state: count devices: %w", err)
	}
	return count, nil
}

// RevokeDevice revokes one device and discards its token hash. It reports
// whether the device existed; revoking an already-revoked device is a no-op
// that still reports it.
func (s *Store) RevokeDevice(ctx context.Context, id string) (bool, error) {
	found := false
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		var exists int
		err := w.tx.QueryRowContext(ctx, `SELECT 1 FROM devices WHERE id = ?`, id).Scan(&exists)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return fmt.Errorf("state: read device: %w", err)
		}
		found = true
		if _, err := w.tx.ExecContext(ctx, `
			UPDATE devices SET revoked_ms = ?, token_hash = '', relay_ticket_hash = ''
			WHERE id = ? AND revoked_ms IS NULL`,
			nowMs(), id); err != nil {
			return fmt.Errorf("state: revoke device: %w", err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return found, nil
}

// DeviceByTokenHash finds the active device whose token hashes to tokenHash.
// A revoked device never matches: its hash is gone. The caller confirms the
// match in constant time.
func (s *Store) DeviceByTokenHash(ctx context.Context, tokenHash string) (*Device, error) {
	device, err := scanDevice(s.Read.QueryRowContext(ctx,
		deviceSelect+` WHERE token_hash = ?`, tokenHash))
	if err != nil {
		return nil, err
	}
	return device, nil
}

// DeviceByID reads one device by its ID, active or revoked.
func (s *Store) DeviceByID(ctx context.Context, id string) (*Device, error) {
	return scanDevice(s.Read.QueryRowContext(ctx,
		deviceSelect+` WHERE id = ?`, id))
}

// DeleteDevice removes one device's row outright, so it never lists again.
// Only a revoked device deletes: an active device's row carries the token
// hash its authentication answers against, and the revoke is what clears
// it. It reports whether a revoked row existed.
func (s *Store) DeleteDevice(ctx context.Context, id string) (bool, error) {
	deleted := false
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		result, err := w.tx.ExecContext(ctx,
			`DELETE FROM devices WHERE id = ? AND revoked_ms IS NOT NULL`, id)
		if err != nil {
			return fmt.Errorf("state: delete device: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("state: count the deleted device: %w", err)
		}
		deleted = affected > 0
		return nil
	})
	if err != nil {
		return false, err
	}
	return deleted, nil
}

// InsertPairingCode records one minted code by its hash and sweeps consumed
// and expired rows older than an hour, so the table stays bounded without a
// sweeper.
func (s *Store) InsertPairingCode(ctx context.Context, hash, mintedBy string, createdMs, expiresMs int64) error {
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := w.tx.ExecContext(ctx, `
			DELETE FROM pairing_codes
			WHERE expires_ms < ? OR (used_ms IS NOT NULL AND used_ms < ?)`,
			createdMs-pairingCodeSweepWindow, createdMs-pairingCodeSweepWindow); err != nil {
			return fmt.Errorf("state: sweep pairing codes: %w", err)
		}
		_, err := w.tx.ExecContext(ctx, `
			INSERT INTO pairing_codes (hash, minted_by, created_ms, expires_ms)
			VALUES (?, NULLIF(?, ''), ?, ?)`,
			hash, mintedBy, createdMs, expiresMs)
		if err != nil {
			return fmt.Errorf("state: insert pairing code: %w", err)
		}
		return nil
	})
}

// CountOutstandingCodes reports how many unexpired, unclaimed codes the
// minter still holds. An empty minter names the local first pairing, whose
// rows carry a NULL minted_by.
func (s *Store) CountOutstandingCodes(ctx context.Context, mintedBy string, now int64) (int, error) {
	var count int
	query := `SELECT count(*) FROM pairing_codes WHERE used_ms IS NULL AND expires_ms > ?`
	args := []any{now}
	if mintedBy == "" {
		query += ` AND minted_by IS NULL`
	} else {
		query += ` AND minted_by = ?`
		args = append(args, mintedBy)
	}
	err := s.Read.QueryRowContext(ctx, query, args...).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("state: count pairing codes: %w", err)
	}
	return count, nil
}

// ClaimPairing atomically consumes one pairing code and enrolls the device it
// authorizes. The check and the writes are one transaction, so a second
// concurrent claim of the same code either loses before the write or sees
// used_ms and fails; the device is enrolled exactly once or not at all. An
// empty relayTicketHash is the direct-pairing shape: the device carries no
// relay ticket.
func (s *Store) ClaimPairing(ctx context.Context, codeHash, name, tokenHash, relayTicketHash string, metadata DeviceMetadata, now int64) (*Device, error) {
	var device *Device
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		var expiresMs, usedMs sql.NullInt64
		err := w.tx.QueryRowContext(ctx, `
			SELECT expires_ms, used_ms FROM pairing_codes WHERE hash = ?`, codeHash,
		).Scan(&expiresMs, &usedMs)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("%w: %s", ErrPairingCodeUnknown, codeHash)
		case err != nil:
			return fmt.Errorf("state: read pairing code: %w", err)
		}
		if usedMs.Valid {
			return fmt.Errorf("%w: claimed at %d", ErrPairingCodeUsed, usedMs.Int64)
		}
		if expiresMs.Int64 < now {
			return fmt.Errorf("%w: expired at %d", ErrPairingCodeExpired, expiresMs.Int64)
		}
		if _, err := w.tx.ExecContext(ctx,
			`UPDATE pairing_codes SET used_ms = ? WHERE hash = ?`, now, codeHash); err != nil {
			return fmt.Errorf("state: consume pairing code: %w", err)
		}
		device = &Device{
			ID:              protocol.NewID(protocol.PrefixDevice),
			Name:            name,
			TokenHash:       tokenHash,
			RelayTicketHash: relayTicketHash,
			CreatedMs:       now,
			Metadata:        metadata,
		}
		if _, err := w.tx.ExecContext(ctx, `
			INSERT INTO devices (id, name, token_hash, relay_ticket_hash, created_ms,
				os, os_version, arch, hostname, app_version, client_kind, model)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			device.ID, device.Name, device.TokenHash, device.RelayTicketHash, device.CreatedMs,
			device.Metadata.Os, device.Metadata.OsVersion, device.Metadata.Arch,
			device.Metadata.Hostname, device.Metadata.AppVersion, device.Metadata.ClientKind,
			device.Metadata.Model); err != nil {
			return fmt.Errorf("state: enroll device: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return device, nil
}

// RenameDevice sets one device's display name and marks it manually named.
// It reports whether the device existed; renaming a revoked device still
// succeeds, so its list row reads the new name.
func (s *Store) RenameDevice(ctx context.Context, id, name string) (bool, error) {
	found := false
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		result, err := w.tx.ExecContext(ctx, `UPDATE devices SET name = ?, name_custom = 1 WHERE id = ?`, name, id)
		if err != nil {
			return fmt.Errorf("state: rename device: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("state: rename device: %w", err)
		}
		found = affected > 0
		return nil
	})
	if err != nil {
		return false, err
	}
	return found, nil
}

// UpdateDeviceMetadata replaces one device's stored metadata wholesale: a
// device reports its own facts, so the caller sends the complete set and
// absent strings mean this build reports no value. It reports whether the
// device existed.
func (s *Store) UpdateDeviceMetadata(ctx context.Context, id string, metadata DeviceMetadata) (bool, error) {
	found := false
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		result, err := w.tx.ExecContext(ctx, `
			UPDATE devices
			SET os = ?, os_version = ?, arch = ?, hostname = ?, app_version = ?, client_kind = ?, model = ?
			WHERE id = ?`,
			metadata.Os, metadata.OsVersion, metadata.Arch,
			metadata.Hostname, metadata.AppVersion, metadata.ClientKind, metadata.Model, id)
		if err != nil {
			return fmt.Errorf("state: update device metadata: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("state: update device metadata: %w", err)
		}
		found = affected > 0
		return nil
	})
	if err != nil {
		return false, err
	}
	return found, nil
}

func scanDevice(row scanner) (*Device, error) {
	var device Device
	err := row.Scan(&device.ID, &device.Name, &device.TokenHash, &device.RelayTicketHash,
		&device.CreatedMs, &device.RevokedMs,
		&device.Metadata.Os, &device.Metadata.OsVersion, &device.Metadata.Arch,
		&device.Metadata.Hostname, &device.Metadata.AppVersion, &device.Metadata.ClientKind,
		&device.Metadata.Model, &device.NameCustom)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: device", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read device: %w", err)
	}
	// A revoked device has no hashes; keep the column contract visible here.
	// A direct-paired active device legitimately carries an empty relay
	// ticket hash, so only the token hash is required.
	if strings.TrimSpace(device.TokenHash) == "" && device.RevokedMs == 0 {
		return nil, fmt.Errorf("state: device %s has an empty token hash", device.ID)
	}
	return &device, nil
}
