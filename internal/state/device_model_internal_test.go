package state

import (
	"context"
	"testing"
)

// TestDeviceModelMigrationBackfillsExistingRowsWithoutCustomFlag proves a
// pre-0038 devices row migrates with empty model and name_custom=false while
// keeping its stored auto name and existing metadata columns, and subsequent
// rename/metadata writes persist both new fields.
func TestDeviceModelMigrationBackfillsExistingRowsWithoutCustomFlag(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	oldStore, err := openWithMigrations(ctx, dir, migrationSet(t, 37, nil))
	if err != nil {
		t.Fatalf("open v37 store: %v", err)
	}
	if _, err := oldStore.DB.ExecContext(ctx, `
		INSERT INTO devices (id, name, token_hash, created_ms, os, os_version, hostname, client_kind)
		VALUES ('dev_legacy_model', 'Android', 'hash-legacy', 10, 'android', '', 'localhost', 'mobile')`); err != nil {
		t.Fatalf("seed legacy device: %v", err)
	}
	if err := oldStore.Close(); err != nil {
		t.Fatalf("close v37 store: %v", err)
	}

	store, err := openWithMigrations(ctx, dir, migrationsFS())
	if err != nil {
		t.Fatalf("migrate store to latest: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	read, err := store.DeviceByID(ctx, "dev_legacy_model")
	if err != nil {
		t.Fatalf("DeviceByID after migration: %v", err)
	}
	if read.Name != "Android" || read.NameCustom || read.Metadata.Model != "" ||
		read.Metadata.Os != "android" || read.Metadata.ClientKind != "mobile" {
		t.Fatalf("migrated device = %+v, want legacy fields preserved and model/custom defaults", read)
	}
	devices, err := store.ListDevices(ctx)
	if err != nil || len(devices) != 1 {
		t.Fatalf("ListDevices after migration = %v, %d, want 1 row", err, len(devices))
	}

	// A reconnect metadata report updates model and version without marking
	// the row manually named; a later rename flips name_custom and survives.
	if ok, err := store.UpdateDeviceMetadata(ctx, read.ID, DeviceMetadata{
		Os: "android", OsVersion: "17", Model: "Xiaomi 17", ClientKind: "mobile",
	}); err != nil || !ok {
		t.Fatalf("UpdateDeviceMetadata = %v, %v", ok, err)
	}
	read, err = store.DeviceByID(ctx, read.ID)
	if err != nil {
		t.Fatalf("DeviceByID after metadata: %v", err)
	}
	if read.Metadata.Model != "Xiaomi 17" || read.Metadata.OsVersion != "17" || read.NameCustom {
		t.Fatalf("after metadata update device = %+v", read)
	}

	if ok, err := store.RenameDevice(ctx, read.ID, "主力机"); err != nil || !ok {
		t.Fatalf("RenameDevice = %v, %v", ok, err)
	}
	if ok, err := store.UpdateDeviceMetadata(ctx, read.ID, DeviceMetadata{
		Os: "android", OsVersion: "17.1", Model: "Xiaomi 17 Pro", ClientKind: "mobile",
	}); err != nil || !ok {
		t.Fatalf("UpdateDeviceMetadata after rename = %v, %v", ok, err)
	}
	read, err = store.DeviceByID(ctx, read.ID)
	if err != nil {
		t.Fatalf("DeviceByID final: %v", err)
	}
	if !read.NameCustom || read.Name != "主力机" || read.Metadata.Model != "Xiaomi 17 Pro" {
		t.Fatalf("custom name lost or model stale: %+v", read)
	}
}
