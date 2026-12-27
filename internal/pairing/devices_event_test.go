package pairing_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/pairing"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// recvDeviceChange waits up to 3s for a devices.changed event and returns it.
func recvDeviceChange(t *testing.T, sub *state.Subscription, what string) state.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		ev, ok := sub.Recv(ctx)
		if !ok {
			t.Fatalf("subscription closed waiting for devices.changed after %s", what)
		}
		if ev.Type == protocol.EventDevicesChanged {
			return ev
		}
	}
}

// assertNoDeviceChange asserts no devices.changed arrives within 150ms.
func assertNoDeviceChange(t *testing.T, sub *state.Subscription, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	for {
		ev, ok := sub.Recv(ctx)
		if !ok {
			return // timed out without a matching event
		}
		if ev.Type == protocol.EventDevicesChanged {
			t.Fatalf("unexpected devices.changed (%s): %s", what, string(ev.Data))
		}
	}
}

// TestDeviceMutationsPublishTransientInvalidation proves the server-side
// half of live device settings: a claim (the same path a relay QR claim
// tunnels into), rename, metadata change, revoke, and delete each emit
// devices.changed on the global feed, while an identical self-reported
// metadata report (every client's reconnect behavior) emits nothing.
func TestDeviceMutationsPublishTransientInvalidation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openPairingStore(t)
	sub := store.SubscribeAll()
	defer sub.Close()
	service := pairing.New(pairing.Options{Store: store})

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	claimed, err := service.Claim(ctx, issued.Code, "Pixel Relay", state.DeviceMetadata{
		Os: "android", AppVersion: "0.1.2", ClientKind: "mobile",
	})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	id := claimed.Device.ID
	ev := recvDeviceChange(t, sub, "claim")
	if !strings.Contains(string(ev.Data), id) {
		t.Errorf("devices.changed payload %s does not name the claimed device %q", string(ev.Data), id)
	}

	if ok, err := service.RenameDevice(ctx, id, "Pixel Renamed"); err != nil || !ok {
		t.Fatalf("RenameDevice: ok=%v err=%v", ok, err)
	}
	recvDeviceChange(t, sub, "rename")

	meta := state.DeviceMetadata{Os: "android", AppVersion: "0.1.3", ClientKind: "mobile"}
	if ok, err := service.UpdateDeviceInfo(ctx, id, meta); err != nil || !ok {
		t.Fatalf("UpdateDeviceInfo changed: ok=%v err=%v", ok, err)
	}
	recvDeviceChange(t, sub, "metadata change")

	// Identical report on reconnect must not broadcast again.
	if ok, err := service.UpdateDeviceInfo(ctx, id, meta); err != nil || !ok {
		t.Fatalf("UpdateDeviceInfo unchanged: ok=%v err=%v", ok, err)
	}
	assertNoDeviceChange(t, sub, "after unchanged metadata report")

	if ok, err := service.Revoke(ctx, id); err != nil || !ok {
		t.Fatalf("Revoke: ok=%v err=%v", ok, err)
	}
	recvDeviceChange(t, sub, "revoke")

	if ok, err := service.Delete(ctx, id); err != nil || !ok {
		t.Fatalf("Delete: ok=%v err=%v", ok, err)
	}
	recvDeviceChange(t, sub, "delete")
}
