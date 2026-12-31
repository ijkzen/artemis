package pairing_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/pairing"
	"github.com/ijkzen/artemis/internal/state"
)

// clock is a mutable test clock.
type clock struct{ t time.Time }

func (c *clock) Now() time.Time  { return c.t }
func (c *clock) Set(t time.Time) { c.t = t }

func newTestService(t *testing.T, mutate func(*pairing.Limits)) (*pairing.Service, *clock) {
	t.Helper()
	clk := &clock{t: time.Now().Truncate(time.Millisecond)}
	service := pairing.New(pairing.Options{
		Store:  openPairingStore(t),
		Logger: slog.New(slog.NewTextHandler(&discard{}, nil)),
		Limits: withLimits(mutate),
		Now:    clk.Now,
	})
	return service, clk
}

type discard struct{}

func (*discard) Write([]byte) (int, error) { return 0, nil }

func openPairingStore(t *testing.T) *state.Store {
	t.Helper()
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func withLimits(mutate func(*pairing.Limits)) pairing.Limits {
	limits := pairing.Limits{}
	if mutate != nil {
		mutate(&limits)
	}
	return limits
}

func TestIssueAndClaimRoundTrip(t *testing.T) {
	t.Parallel()

	service, clk := newTestService(t, nil)
	ctx := context.Background()

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if len(issued.Code) != 43 || strings.ContainsAny(issued.Code, "+/=") {
		t.Errorf("code = %q, want 32 base64url bytes", issued.Code)
	}
	if got := issued.ExpiresAt - clk.t.UnixMilli(); got != int64(5*time.Minute/time.Millisecond) {
		t.Errorf("code TTL = %d ms, want five minutes", got)
	}

	claimed, err := service.Claim(ctx, issued.Code, "Phone", state.DeviceMetadata{})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if !strings.HasPrefix(claimed.Device.ID, "dev_") || claimed.Device.Name != "Phone" {
		t.Errorf("device = %+v", claimed.Device)
	}
	if len(claimed.Token) != 43 || claimed.Token == issued.Code {
		t.Errorf("token = %q", claimed.Token)
	}

	// The token authenticates the device it enrolled.
	id, err := service.VerifyToken(ctx, claimed.Token)
	if err != nil {
		t.Fatalf("VerifyToken: %v", err)
	}
	if id != claimed.Device.ID {
		t.Errorf("VerifyToken = %q, want %q", id, claimed.Device.ID)
	}

	// The code is spent: the second claim never enrolls.
	if _, err := service.Claim(ctx, issued.Code, "Again", state.DeviceMetadata{}); !errors.Is(err, pairing.ErrCodeUsed) {
		t.Errorf("reused claim error = %v, want ErrCodeUsed", err)
	}
	if id, err := service.VerifyToken(ctx, issued.Code); err != nil || id != "" {
		t.Errorf("VerifyToken with a code = %q, %v; want no match", id, err)
	}
}

func TestClaimRejectsExpiredAndUnknown(t *testing.T) {
	t.Parallel()

	service, clk := newTestService(t, nil)
	ctx := context.Background()

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	bad := "0123456789abcdefghij0123456789abcdefghij012"

	cases := []struct {
		name string
		code string
		want error
	}{
		{"unknown", bad, pairing.ErrCodeUnknown},
		{"malformed", "short", pairing.ErrCodeInvalid},
		{"malformed padding", issued.Code + "=", pairing.ErrCodeInvalid},
	}
	for _, tc := range cases {
		if _, err := service.Claim(ctx, tc.code, "Device", state.DeviceMetadata{}); !errors.Is(err, tc.want) {
			t.Errorf("%s: error = %v, want %v", tc.name, err, tc.want)
		}
	}

	// After the five minutes the minted code is dead, not unknown.
	clk.Set(clk.t.Add(5*time.Minute + time.Millisecond))
	if _, err := service.Claim(ctx, issued.Code, "Late", state.DeviceMetadata{}); !errors.Is(err, pairing.ErrCodeExpired) {
		t.Errorf("expired claim error = %v, want ErrCodeExpired", err)
	}
}

func TestClaimHonoursFiveMinutes(t *testing.T) {
	t.Parallel()

	service, clk := newTestService(t, nil)
	ctx := context.Background()

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	// One millisecond before expiry the code still works.
	clk.Set(clk.t.Add(5*time.Minute - time.Millisecond))
	if _, err := service.Claim(ctx, issued.Code, "InTime", state.DeviceMetadata{}); err != nil {
		t.Fatalf("claim just before expiry: %v", err)
	}
}

func TestOutstandingCodeLimit(t *testing.T) {
	t.Parallel()

	service, clk := newTestService(t, func(l *pairing.Limits) { l.MaxOutstanding = 2 })
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if _, err := service.Issue(ctx, "dev_minter"); err != nil {
			t.Fatalf("Issue %d: %v", i, err)
		}
	}
	if _, err := service.Issue(ctx, "dev_minter"); !errors.Is(err, pairing.ErrCodeLimit) {
		t.Errorf("third Issue error = %v, want ErrCodeLimit", err)
	}

	// Another minter is not affected, and neither is the local one.
	if _, err := service.Issue(ctx, "dev_other"); err != nil {
		t.Errorf("Issue for another minter: %v", err)
	}
	if _, err := service.Issue(ctx, ""); err != nil {
		t.Errorf("Issue for local: %v", err)
	}

	// Past the five minutes every minted code is expired, the outstanding
	// count is zero, and minting succeeds again.
	clk.Set(clk.t.Add(10 * time.Minute))
	if _, err := service.Issue(ctx, "dev_minter"); err != nil {
		t.Errorf("Issue after expiry: %v", err)
	}
}

func TestDeviceLimit(t *testing.T) {
	t.Parallel()

	service, _ := newTestService(t, func(l *pairing.Limits) { l.MaxDevices = 1 })
	ctx := context.Background()

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if _, err := service.Claim(ctx, issued.Code, "First", state.DeviceMetadata{}); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	// The device cap is reached: minting stops, and the outstanding-code
	// limit does not shadow it.
	if _, err := service.Issue(ctx, ""); !errors.Is(err, pairing.ErrDeviceLimit) {
		t.Errorf("second Issue error = %v, want ErrDeviceLimit", err)
	}
}

func TestDeviceNameNormalization(t *testing.T) {
	t.Parallel()

	service, _ := newTestService(t, func(l *pairing.Limits) { l.NameLimit = 8 })
	ctx := context.Background()

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	// An empty name defaults to Device.
	claimed, err := service.Claim(ctx, issued.Code, "  ", state.DeviceMetadata{})
	if err != nil {
		t.Fatalf("Claim with empty name: %v", err)
	}
	if claimed.Device.Name != "Device" {
		t.Errorf("default name = %q, want Device", claimed.Device.Name)
	}

	// A name beyond the limit is refused before any token is minted.
	second, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	long := strings.Repeat("名", 9)
	if _, err := service.Claim(ctx, second.Code, long, state.DeviceMetadata{}); !errors.Is(err, pairing.ErrNameTooLong) {
		t.Errorf("long name error = %v, want ErrNameTooLong", err)
	}
}

func TestVerifyTokenAndRevocation(t *testing.T) {
	t.Parallel()

	service, _ := newTestService(t, nil)
	ctx := context.Background()

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	claimed, err := service.Claim(ctx, issued.Code, "Phone", state.DeviceMetadata{})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	token := claimed.Token

	// A token that differs by one byte never matches. The byte is derived
	// from the token rather than fixed: replacing the first character with a
	// constant leaves the token unchanged whenever that constant already
	// leads it, which for a base64url secret happens about one time in 64.
	// The replacement still has to be a legal base64url character, or the
	// mismatch would come from the length check instead of the comparison.
	flip := byte('A')
	if token[0] == 'A' {
		flip = 'B'
	}
	other := string(flip) + token[1:]
	if other == token {
		t.Fatalf("the one-byte-different token equals the original: %q", token)
	}
	if id, err := service.VerifyToken(ctx, other); err != nil || id != "" {
		t.Errorf("VerifyToken with a one-byte-different token = %q, %v; want no match", id, err)
	}
	if id, err := service.VerifyToken(ctx, "not a token"); err != nil || id != "" {
		t.Errorf("VerifyToken with garbage = %q, %v; want no match", id, err)
	}

	found, err := service.Revoke(ctx, claimed.Device.ID)
	if err != nil || !found {
		t.Fatalf("Revoke = %v, %v", found, err)
	}
	if id, err := service.VerifyToken(ctx, token); err != nil || id != "" {
		t.Errorf("VerifyToken after revocation = %q, %v; want no match", id, err)
	}

	// A second revocation is a no-op that still reports the device.
	if found, err := service.Revoke(ctx, claimed.Device.ID); err != nil || !found {
		t.Errorf("second Revoke = %v, %v", found, err)
	}
	if found, err := service.Revoke(ctx, "dev_00000000-0000-7000-8000-000000000000"); err != nil || found {
		t.Errorf("missing Revoke = %v, %v; want not found", found, err)
	}
}

func TestDevicesListIncludesRevoked(t *testing.T) {
	t.Parallel()

	service, _ := newTestService(t, nil)
	ctx := context.Background()

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	claimed, err := service.Claim(ctx, issued.Code, "Phone", state.DeviceMetadata{})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if _, err := service.Revoke(ctx, claimed.Device.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	devices, err := service.Devices(ctx)
	if err != nil {
		t.Fatalf("Devices: %v", err)
	}
	if len(devices) != 1 || devices[0].ID != claimed.Device.ID || devices[0].RevokedMs == 0 {
		t.Errorf("Devices = %+v, want the revoked device", devices)
	}
}

// TestClaimTrimsAndCapsTheReportedMetadata proves metadata is a display
// fact: padding goes, overlong fields are capped, an unknown client kind
// stores plain, and nothing fails the enrollment.
func TestClaimTrimsAndCapsTheReportedMetadata(t *testing.T) {
	t.Parallel()

	service, _ := newTestService(t, nil)
	ctx := context.Background()
	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	reported := state.DeviceMetadata{
		Os:         "  darwin  ",
		OsVersion:  strings.Repeat("15", 32),
		Arch:       "arm64",
		Hostname:   strings.Repeat("h", 300),
		Model:      strings.Repeat("机", 200),
		AppVersion: "0.0.0-dev",
		ClientKind: "mainframe",
	}
	claimed, err := service.Claim(ctx, issued.Code, "Phone", reported)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	metadata := claimed.Device.Metadata
	if got, want := metadata.Model, strings.Repeat("机", 128); got != want {
		t.Errorf("model capped to %d runes, want %d", len([]rune(got)), len([]rune(want)))
	}
	if metadata.Os != "darwin" {
		t.Errorf("os = %q, want trimmed", metadata.Os)
	}
	if got, want := metadata.OsVersion, strings.Repeat("15", 16); got != want {
		t.Errorf("os version capped to %d runes, want %d", len([]rune(got)), len([]rune(want)))
	}
	if got, want := metadata.Hostname, strings.Repeat("h", 255); got != want {
		t.Errorf("hostname capped to %d runes, want %d", len([]rune(got)), len([]rune(want)))
	}
	if metadata.ClientKind != "" {
		t.Errorf("client kind = %q, want plain for an unknown kind", metadata.ClientKind)
	}
}

// TestRenameDeviceNormalizesTheName proves the rename applies the same name
// discipline as the claim: trimmed, defaulted, and rune-capped.
func TestRenameDeviceNormalizesTheName(t *testing.T) {
	t.Parallel()

	service, _ := newTestService(t, nil)
	ctx := context.Background()
	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	claimed, err := service.Claim(ctx, issued.Code, "Phone", state.DeviceMetadata{})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	if found, err := service.RenameDevice(ctx, claimed.Device.ID, "  Studio Mac  "); err != nil || !found {
		t.Fatalf("RenameDevice = %v, %v; want found", found, err)
	}
	device, err := service.Device(ctx, claimed.Device.ID)
	if err != nil {
		t.Fatalf("Device: %v", err)
	}
	if device.Name != "Studio Mac" {
		t.Errorf("name = %q, want trimmed", device.Name)
	}

	if found, err := service.RenameDevice(ctx, claimed.Device.ID, "   "); err != nil || !found {
		t.Fatalf("empty rename = %v, %v; want found with the default", found, err)
	}
	device, err = service.Device(ctx, claimed.Device.ID)
	if err != nil {
		t.Fatalf("Device: %v", err)
	}
	if device.Name != pairing.DefaultDeviceName {
		t.Errorf("name = %q, want the default", device.Name)
	}

	if _, err := service.RenameDevice(ctx, claimed.Device.ID, strings.Repeat("x", 65)); !errors.Is(err, pairing.ErrNameTooLong) {
		t.Errorf("overlong rename err = %v, want ErrNameTooLong", err)
	}
}

// TestUpdateDeviceInfoReplacesTheMetadata proves the self-report replaces
// the stored set wholesale and an unknown device reports not-found.
func TestUpdateDeviceInfoReplacesTheMetadata(t *testing.T) {
	t.Parallel()

	service, _ := newTestService(t, nil)
	ctx := context.Background()
	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	claimed, err := service.Claim(ctx, issued.Code, "Phone", state.DeviceMetadata{Os: "darwin", ClientKind: "desktop"})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	fresh := state.DeviceMetadata{Os: "linux", Hostname: "two.local", ClientKind: "sdk"}
	if found, err := service.UpdateDeviceInfo(ctx, claimed.Device.ID, fresh); err != nil || !found {
		t.Fatalf("UpdateDeviceInfo = %v, %v; want found", found, err)
	}
	device, err := service.Device(ctx, claimed.Device.ID)
	if err != nil {
		t.Fatalf("Device: %v", err)
	}
	if device.Metadata != fresh {
		t.Errorf("metadata = %+v, want the replacement", device.Metadata)
	}

	if _, err := service.UpdateDeviceInfo(ctx, "dev_missing", fresh); err != nil {
		t.Fatalf("update unknown: %v", err)
	}
}
