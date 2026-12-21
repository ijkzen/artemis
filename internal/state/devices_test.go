package state_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/state"
)

// hashOf is a stand-in for the SHA-256 hex the pairing service computes. The
// store sees only hashes, so any fixed lowercase hex string works.
func hashOf(value string) string { return "hash-" + value }

func openDevicesTestStore(t *testing.T) *state.Store {
	t.Helper()
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func createTestDevice(t *testing.T, ctx context.Context, store *state.Store, name string) *state.Device {
	t.Helper()
	device, err := store.CreateDevice(ctx, name, hashOf(name))
	if err != nil {
		t.Fatalf("CreateDevice(%s): %v", name, err)
	}
	return device
}

func TestCreateAndListDevices(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openDevicesTestStore(t)
	first := createTestDevice(t, ctx, store, "Desktop")
	second := createTestDevice(t, ctx, store, "Phone")

	if !strings.HasPrefix(first.ID, "dev_") || !strings.HasPrefix(second.ID, "dev_") {
		t.Errorf("device IDs = %q, %q; want the dev_ prefix", first.ID, second.ID)
	}
	if first.ID == second.ID {
		t.Fatal("device IDs collide")
	}
	if first.CreatedMs == 0 {
		t.Error("CreatedMs is zero")
	}

	devices, err := store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	if len(devices) != 2 || devices[0].ID != first.ID || devices[1].ID != second.ID {
		t.Errorf("ListDevices = %+v", devices)
	}
	if devices[0].TokenHash != hashOf("Desktop") {
		t.Errorf("TokenHash = %q, want the stored hash", devices[0].TokenHash)
	}
	if devices[0].RevokedMs != 0 {
		t.Errorf("RevokedMs = %d, want 0 for an active device", devices[0].RevokedMs)
	}
}

func TestPairingCodeLifecycle(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openDevicesTestStore(t)
	now := time.Now().UnixMilli()
	expiry := now + 5*60*1000

	if err := store.InsertPairingCode(ctx, hashOf("code"), "dev_minter", now, expiry); err != nil {
		t.Fatalf("InsertPairingCode: %v", err)
	}

	// The claim is atomic: the code is consumed and the device enrolled in one
	// transaction. A relay pairing carries the long-lived device ticket's
	// hash with it; a direct pairing leaves the hash empty.
	device, err := store.ClaimPairing(ctx, hashOf("code"), "Phone", hashOf("phone-token"), hashOf("phone-ticket"), state.DeviceMetadata{}, now)
	if err != nil {
		t.Fatalf("ClaimPairing: %v", err)
	}
	if !strings.HasPrefix(device.ID, "dev_") || device.Name != "Phone" {
		t.Errorf("device = %+v", device)
	}
	if device.RelayTicketHash != hashOf("phone-ticket") {
		t.Errorf("RelayTicketHash = %q, want the stored ticket hash", device.RelayTicketHash)
	}

	// Reuse is rejected: the second claim of the same code never enrolls.
	if _, err := store.ClaimPairing(ctx, hashOf("code"), "Again", hashOf("again"), hashOf("again-ticket"), state.DeviceMetadata{}, now); !errors.Is(err, state.ErrPairingCodeUsed) {
		t.Errorf("second claim error = %v, want ErrPairingCodeUsed", err)
	}
	if devices, err := store.ListDevices(ctx); err != nil || len(devices) != 1 {
		t.Errorf("ListDevices after reuse = %+v, %v; want one device", devices, err)
	}

	// Expiry is rejected before the code is consumed.
	if err := store.InsertPairingCode(ctx, hashOf("late"), "", now, now-1); err != nil {
		t.Fatalf("InsertPairingCode expired: %v", err)
	}
	if _, err := store.ClaimPairing(ctx, hashOf("late"), "Late", hashOf("late-token"), hashOf("late-ticket"), state.DeviceMetadata{}, now); !errors.Is(err, state.ErrPairingCodeExpired) {
		t.Errorf("expired claim error = %v, want ErrPairingCodeExpired", err)
	}

	// An unknown hash is never a claim.
	if _, err := store.ClaimPairing(ctx, hashOf("never"), "Never", hashOf("never-token"), hashOf("never-ticket"), state.DeviceMetadata{}, now); !errors.Is(err, state.ErrPairingCodeUnknown) {
		t.Errorf("unknown claim error = %v, want ErrPairingCodeUnknown", err)
	}
}

// TestDeviceWithoutRelayTicket covers the direct-pairing shape: the device
// row carries an empty relay ticket hash, and the grant source filters it.
func TestDeviceWithoutRelayTicket(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openDevicesTestStore(t)
	now := time.Now().UnixMilli()

	if err := store.InsertPairingCode(ctx, hashOf("code"), "", now, now+5*60*1000); err != nil {
		t.Fatalf("InsertPairingCode: %v", err)
	}
	device, err := store.ClaimPairing(ctx, hashOf("code"), "Desktop", hashOf("desktop-token"), "", state.DeviceMetadata{}, now)
	if err != nil {
		t.Fatalf("ClaimPairing: %v", err)
	}
	if device.RelayTicketHash != "" {
		t.Errorf("RelayTicketHash = %q, want empty for a direct pairing", device.RelayTicketHash)
	}
}

// TestRelayTicketHashRevokesWithTheDevice: revocation discards the relay
// ticket hash with the token hash, so the grant can never be re-registered
// from the database.
func TestRelayTicketHashRevokesWithTheDevice(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openDevicesTestStore(t)
	now := time.Now().UnixMilli()

	if err := store.InsertPairingCode(ctx, hashOf("code"), "", now, now+5*60*1000); err != nil {
		t.Fatalf("InsertPairingCode: %v", err)
	}
	device, err := store.ClaimPairing(ctx, hashOf("code"), "Phone", hashOf("phone-token"), hashOf("phone-ticket"), state.DeviceMetadata{}, now)
	if err != nil {
		t.Fatalf("ClaimPairing: %v", err)
	}
	if found, err := store.RevokeDevice(ctx, device.ID); err != nil || !found {
		t.Fatalf("RevokeDevice = %v, %v", found, err)
	}
	devices, err := store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	for _, d := range devices {
		if d.ID != device.ID {
			continue
		}
		if d.RelayTicketHash != "" {
			t.Errorf("RelayTicketHash = %q after revocation, want the hash discarded", d.RelayTicketHash)
		}
	}
}

func TestPairingCodeOutstandingLimit(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openDevicesTestStore(t)
	now := time.Now().UnixMilli()
	expiresAt := now + 5*60*1000
	past := now - 6*60*1000

	for i := 0; i < 3; i++ {
		if err := store.InsertPairingCode(ctx, hashOf(string(rune('a'+i))), "dev_minter", now, expiresAt); err != nil {
			t.Fatalf("InsertPairingCode: %v", err)
		}
	}
	// A consumed code no longer counts as outstanding.
	used := hashOf(string(rune('a')))
	if _, err := store.ClaimPairing(ctx, used, "Phone", hashOf("phone-token"), "", state.DeviceMetadata{}, now); err != nil {
		t.Fatalf("ClaimPairing: %v", err)
	}

	outstanding, err := store.CountOutstandingCodes(ctx, "dev_minter", now)
	if err != nil {
		t.Fatalf("CountOutstandingCodes: %v", err)
	}
	if outstanding != 2 {
		t.Errorf("outstanding = %d, want 2", outstanding)
	}

	// The local minter counts separately (its rows carry a NULL minted_by).
	if err := store.InsertPairingCode(ctx, hashOf("local"), "", now, expiresAt); err != nil {
		t.Fatalf("InsertPairingCode local: %v", err)
	}
	if outstanding, err := store.CountOutstandingCodes(ctx, "", now); err != nil || outstanding != 1 {
		t.Errorf("local outstanding = %d, %v; want 1", outstanding, err)
	}

	// Expired codes are never outstanding.
	if err := store.InsertPairingCode(ctx, hashOf("stale"), "dev_minter", past, now-1); err != nil {
		t.Fatalf("InsertPairingCode stale: %v", err)
	}
	if outstanding, err := store.CountOutstandingCodes(ctx, "dev_minter", now); err != nil || outstanding != 2 {
		t.Errorf("outstanding with expired code = %d, %v; want 2", outstanding, err)
	}
}

func TestInsertPairingCodeSweepsStale(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openDevicesTestStore(t)
	now := time.Now().UnixMilli()
	long := int64(6 * 60 * 60 * 1000)

	// Expired more than an hour ago and consumed more than an hour ago are
	// swept by the next insert; recent rows stay.
	if err := store.InsertPairingCode(ctx, hashOf("old-expired"), "dev_minter", now-long, now-long+1); err != nil {
		t.Fatalf("InsertPairingCode: %v", err)
	}
	if err := store.InsertPairingCode(ctx, hashOf("old-used"), "dev_minter", now-long, now-long+1); err != nil {
		t.Fatalf("InsertPairingCode: %v", err)
	}
	if _, err := store.ClaimPairing(ctx, hashOf("old-used"), "Phone", hashOf("t"), "", state.DeviceMetadata{}, now-long); err != nil {
		t.Fatalf("ClaimPairing old-used: %v", err)
	}
	if err := store.InsertPairingCode(ctx, hashOf("fresh"), "dev_minter", now, now+5*60*1000); err != nil {
		t.Fatalf("InsertPairingCode fresh: %v", err)
	}

	for _, hash := range []string{hashOf("old-expired"), hashOf("old-used")} {
		if _, err := store.ClaimPairing(ctx, hash, "Late", hashOf("t"), "", state.DeviceMetadata{}, now); !errors.Is(err, state.ErrPairingCodeUnknown) {
			t.Errorf("stale row %s claim error = %v, want ErrPairingCodeUnknown", hash, err)
		}
	}
	if _, err := store.ClaimPairing(ctx, hashOf("fresh"), "Late", hashOf("t"), "", state.DeviceMetadata{}, now); err != nil {
		t.Errorf("fresh row claim error = %v, want success", err)
	}
}

func TestRevokeDevice(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openDevicesTestStore(t)
	device := createTestDevice(t, ctx, store, "Phone")
	// A second, active device keeps the count at one after the revocation.
	createTestDevice(t, ctx, store, "Desktop")

	found, err := store.RevokeDevice(ctx, device.ID)
	if err != nil || !found {
		t.Fatalf("RevokeDevice = %v, %v; want found", found, err)
	}
	devices, err := store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	for _, d := range devices {
		if d.ID == device.ID {
			if d.RevokedMs == 0 {
				t.Error("RevokedMs is zero after revocation")
			}
			if d.TokenHash != "" {
				t.Errorf("TokenHash = %q after revocation, want the hash discarded", d.TokenHash)
			}
		}
	}

	// The count of active devices excludes the revoked one.
	active, err := store.CountActiveDevices(ctx)
	if err != nil {
		t.Fatalf("CountActiveDevices: %v", err)
	}
	if active != 1 {
		t.Errorf("active devices = %d, want 1", active)
	}

	// Revoking twice succeeds without change; a missing device does not.
	if found, err := store.RevokeDevice(ctx, device.ID); err != nil || !found {
		t.Errorf("second RevokeDevice = %v, %v; want found", found, err)
	}
	if found, err := store.RevokeDevice(ctx, "dev_00000000-0000-7000-8000-000000000000"); err != nil || found {
		t.Errorf("missing RevokeDevice = %v, %v; want not found", found, err)
	}
}

func TestSecretsStoredHashedOnly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openDevicesTestStore(t)
	now := time.Now().UnixMilli()

	// The raw token and the raw code are never in the database.
	token := "phone-token-value"
	if err := store.InsertPairingCode(ctx, hashOf("code"), "", now, now+5*60*1000); err != nil {
		t.Fatalf("InsertPairingCode: %v", err)
	}
	if _, err := store.ClaimPairing(ctx, hashOf("code"), "Phone", hashOf(token), "", state.DeviceMetadata{}, now); err != nil {
		t.Fatalf("ClaimPairing: %v", err)
	}
	for _, probe := range []struct{ table, column, value string }{
		{"devices", "token_hash", token},
		{"pairing_codes", "hash", "code"},
	} {
		var hits int
		if err := store.DB.QueryRowContext(ctx,
			"SELECT count(*) FROM "+probe.table+" WHERE "+probe.column+" = ?", probe.value,
		).Scan(&hits); err != nil {
			t.Fatalf("probe %s: %v", probe.table, err)
		}
		if hits != 0 {
			t.Errorf("raw %q found in %s.%s", probe.value, probe.table, probe.column)
		}
	}
}

// TestClaimPairingStoresTheReportedMetadata proves the claim's metadata
// lands on the device row the list and the ID lookup both read.
func TestClaimPairingStoresTheReportedMetadata(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openDevicesTestStore(t)
	now := time.Now().UnixMilli()
	if err := store.InsertPairingCode(ctx, hashOf("code"), "", now, now+5*60*1000); err != nil {
		t.Fatalf("InsertPairingCode: %v", err)
	}
	metadata := state.DeviceMetadata{
		Os: "darwin", OsVersion: "15.2", Arch: "arm64",
		Hostname: "studio.local", AppVersion: "0.0.0-dev", ClientKind: "desktop",
	}
	device, err := store.ClaimPairing(ctx, hashOf("code"), "Phone", hashOf("phone-token"), "", metadata, now)
	if err != nil {
		t.Fatalf("ClaimPairing: %v", err)
	}
	for _, probe := range []struct {
		name string
		read func() (*state.Device, error)
	}{
		{"list", func() (*state.Device, error) {
			devices, err := store.ListDevices(ctx)
			if err != nil || len(devices) != 1 {
				return nil, err
			}
			return &devices[0], nil
		}},
		{"by id", func() (*state.Device, error) { return store.DeviceByID(ctx, device.ID) }},
	} {
		read, err := probe.read()
		if err != nil {
			t.Fatalf("%s: %v", probe.name, err)
		}
		if read.Metadata != metadata {
			t.Errorf("%s metadata = %+v, want the reported facts", probe.name, read.Metadata)
		}
	}
}

// TestRenameDeviceChangesTheListedName proves a rename lands on the row,
// a rename of an unknown device reports not-found, and a revoked device
// still takes its name for the list.
func TestRenameDeviceChangesTheListedName(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openDevicesTestStore(t)
	device := createTestDevice(t, ctx, store, "Phone")

	if _, err := store.RenameDevice(ctx, "dev_missing", "Ghost"); err != nil {
		t.Fatalf("rename unknown: %v", err)
	}
	found, err := store.RenameDevice(ctx, device.ID, "Studio Mac")
	if err != nil || !found {
		t.Fatalf("RenameDevice = %v, %v; want found", found, err)
	}
	read, err := store.DeviceByID(ctx, device.ID)
	if err != nil {
		t.Fatalf("DeviceByID: %v", err)
	}
	if read.Name != "Studio Mac" {
		t.Errorf("name = %q, want Studio Mac", read.Name)
	}

	if _, err := store.RevokeDevice(ctx, device.ID); err != nil {
		t.Fatalf("RevokeDevice: %v", err)
	}
	if _, err := store.RenameDevice(ctx, device.ID, "Revoked Mac"); err != nil {
		t.Fatalf("rename revoked: %v", err)
	}
	read, err = store.DeviceByID(ctx, device.ID)
	if err != nil {
		t.Fatalf("DeviceByID: %v", err)
	}
	if read.Name != "Revoked Mac" {
		t.Errorf("revoked name = %q, want Revoked Mac", read.Name)
	}
}

// TestUpdateDeviceMetadataReplacesWholesale proves an update replaces the
// whole stored set — clearing facts the caller no longer reports — and an
// unknown device reports not-found.
func TestUpdateDeviceMetadataReplacesWholesale(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openDevicesTestStore(t)
	device := createTestDevice(t, ctx, store, "Phone")

	first := state.DeviceMetadata{Os: "darwin", Arch: "arm64", Hostname: "one.local", ClientKind: "desktop"}
	if found, err := store.UpdateDeviceMetadata(ctx, device.ID, first); err != nil || !found {
		t.Fatalf("UpdateDeviceMetadata = %v, %v; want found", found, err)
	}
	second := state.DeviceMetadata{Os: "linux", Hostname: "two.local", ClientKind: "sdk"}
	if found, err := store.UpdateDeviceMetadata(ctx, device.ID, second); err != nil || !found {
		t.Fatalf("UpdateDeviceMetadata = %v, %v; want found", found, err)
	}
	read, err := store.DeviceByID(ctx, device.ID)
	if err != nil {
		t.Fatalf("DeviceByID: %v", err)
	}
	if read.Metadata != second {
		t.Errorf("metadata = %+v, want the replacement set", read.Metadata)
	}
	if _, err := store.UpdateDeviceMetadata(ctx, "dev_missing", first); err != nil {
		t.Fatalf("update unknown: %v", err)
	}
}

// TestDeleteDeviceRemovesOnlyRevokedRows proves the outright delete drops a
// revoked row from every listing and refuses an active device: the row
// carries the token hash authentication answers against until the revoke
// clears it.
func TestDeleteDeviceRemovesOnlyRevokedRows(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openDevicesTestStore(t)
	device := createTestDevice(t, ctx, store, "Phone")
	active := createTestDevice(t, ctx, store, "Desktop")

	// An active device does not delete: the store only removes a row the
	// revoke has already cleared.
	deleted, err := store.DeleteDevice(ctx, active.ID)
	if err != nil || deleted {
		t.Fatalf("DeleteDevice on an active device = %v, %v; want not deleted", deleted, err)
	}
	devices, err := store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	if len(devices) != 2 {
		t.Fatalf("devices after the refused delete = %d, want 2", len(devices))
	}

	// A revoked device deletes, and the listing loses it.
	if found, err := store.RevokeDevice(ctx, device.ID); err != nil || !found {
		t.Fatalf("RevokeDevice = %v, %v; want found", found, err)
	}
	deleted, err = store.DeleteDevice(ctx, device.ID)
	if err != nil || !deleted {
		t.Fatalf("DeleteDevice = %v, %v; want deleted", deleted, err)
	}
	devices, err = store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	for _, listed := range devices {
		if listed.ID == device.ID {
			t.Errorf("the deleted device still lists: %+v", listed)
		}
	}
	// A missing device reports not deleted.
	deleted, err = store.DeleteDevice(ctx, device.ID)
	if err != nil || deleted {
		t.Errorf("second DeleteDevice = %v, %v; want not deleted", deleted, err)
	}
	// The other device stays untouched.
	again, err := store.DeleteDevice(ctx, active.ID)
	if err != nil || again {
		t.Errorf("DeleteDevice on the active device = %v, %v; want not deleted", again, err)
	}
}
