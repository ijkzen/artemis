// Package pairing owns device enrollment: the short-lived single-use codes a
// paired device or the local operator mints, the atomic claim that turns one
// code into one device token, the constant-time verification of those tokens,
// and per-device revocation.
//
// The server stores only SHA-256 hashes of codes and tokens; the clear values
// exist once, in the mint response and the claim response, and are the
// caller's to carry in the QR payload and the client's token store.
package pairing

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// Secret entropy. Codes and device tokens are both 32 random bytes rendered
// in base64url without padding, so a screenshot of an unused QR is as strong
// as the token it carries.
const (
	secretBytes = 32
	secretLen   = 43 // base64url of 32 bytes, no padding
)

// Defaults of the zero-value Limits.
const (
	// DefaultCodeTTL is the five minutes a pairing code stays redeemable.
	DefaultCodeTTL = 5 * time.Minute
	// DefaultMaxDevices caps the active devices one server holds.
	DefaultMaxDevices = 32
	// DefaultMaxOutstanding caps the unclaimed codes one minter holds.
	DefaultMaxOutstanding = 8
	// DefaultNameLimit caps a device name in runes.
	DefaultNameLimit = 64
	// DefaultDeviceName is the name a device claims with no name of its own.
	DefaultDeviceName = "Device"
)

// Errors the service returns; the HTTP handler maps each to its own wire
// error. They never carry a code or a token value.
var (
	// ErrCodeInvalid reports a claim whose code is not a 32-byte base64url value.
	ErrCodeInvalid = errors.New("pairing: code is malformed")
	// ErrCodeUnknown reports a claim of a code this server never minted.
	ErrCodeUnknown = errors.New("pairing: code is unknown")
	// ErrCodeUsed reports the second claim of a single-use code.
	ErrCodeUsed = errors.New("pairing: code is already used")
	// ErrCodeExpired reports a claim after the code expired.
	ErrCodeExpired = errors.New("pairing: code is expired")
	// ErrCodeLimit reports a minter holding too many outstanding codes.
	ErrCodeLimit = errors.New("pairing: too many outstanding codes")
	// ErrDeviceLimit reports the server's device cap.
	ErrDeviceLimit = errors.New("pairing: device limit reached")
	// ErrDeviceActive refuses a delete of an active device: the revoke is
	// what clears its token hash, and only a revoked row deletes.
	ErrDeviceActive = errors.New("pairing: the device is not revoked")
	// ErrNameTooLong reports a device name beyond the rune limit.
	ErrNameTooLong = errors.New("pairing: device name is too long")
	// ErrRelayUnavailable reports a relay pairing whose grant cannot be
	// registered at the relay: the relay is at its grant cap. The mint or
	// claim fails cleanly — a refused mint leaves no code behind, and a
	// refused claim leaves the code redeemable — so the caller retries once
	// the relay has room.
	ErrRelayUnavailable = errors.New("pairing: the relay cannot accept another grant")
)

// RelayMaxGrants is the relay's documented per-server grant cap, the budget
// the relay pairing keeps itself inside: device grants and live pair grants
// together must never reach it, because a grant the relay refuses is a
// credential that cannot work.
const RelayMaxGrants = relayproto.MaxGrantsPerServer

// pairGrantSkew is the skew past a pair grant's expiry the relay still
// honors; the service retires the accounting at the same point.
const pairGrantSkew = time.Minute

// Limits bound enrollment. The zero value uses the documented defaults.
type Limits struct {
	// CodeTTL is how long a minted code stays redeemable. Zero uses the
	// documented five minutes.
	CodeTTL time.Duration
	// MaxDevices caps the active devices. Zero uses the documented default.
	MaxDevices int
	// MaxOutstanding caps the unclaimed codes one minter may hold. Zero uses
	// the documented default.
	MaxOutstanding int
	// NameLimit caps a device name in runes. Zero uses the documented default.
	NameLimit int
}

// Options configures the service.
type Options struct {
	// Store is the state store. Required.
	Store *state.Store
	// Logger receives security events. Nil means slog.Default.
	Logger *slog.Logger
	// Limits bound enrollment. Zero values use the documented defaults.
	Limits Limits
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// Grants receives the relay grant lifecycle of a pairing that runs over
	// the relay. Nil pairs direct: no pair grant is minted, and claims
	// return no device ticket. The server's relay leg implements it.
	Grants GrantSink
}

// SetGrants swaps the relay grant lifecycle the pairing drives. The
// daemon's relay leg swap installs a fresh leg's sink and a removal drops
// it to nil; a nil sink pairs direct.
func (s *Service) SetGrants(sink GrantSink) {
	s.grantsMu.Lock()
	s.relayGrants = sink
	s.grantsMu.Unlock()
}

// grants reads the relay grant sink under its lock.
func (s *Service) grants() GrantSink {
	s.grantsMu.Lock()
	defer s.grantsMu.Unlock()
	return s.relayGrants
}

// GrantSink is the relay grant lifecycle a relay pairing drives. The pair
// grant is published when a code is minted; a successful claim revokes it
// (streams kept: the claim rode one) and publishes the long-lived device
// grant; deleting the device revokes that grant with its streams.
type GrantSink interface {
	Publish(grant relayproto.Grant) bool
	Revoke(grantID string, closeStreams bool) bool
}

// confirmedGrantSink is the optional ack-confirmed extension of GrantSink.
// The real relay leg implements it so a minted pair code or issued device
// ticket is only returned after the relay has acknowledged and applied the
// grant; callers of a newly returned ticket never hit a ticket_not_found 401.
// Test sinks that apply Publish synchronously satisfy GrantSink alone.
type confirmedGrantSink interface {
	PublishConfirmed(ctx context.Context, grant relayproto.Grant) bool
}

// publishGrant publishes a grant for immediate use: confirmed with the relay
// when the sink supports it, otherwise through GrantSink.Publish.
func publishGrant(ctx context.Context, sink GrantSink, grant relayproto.Grant) bool {
	if s, ok := sink.(confirmedGrantSink); ok {
		return s.PublishConfirmed(ctx, grant)
	}
	return sink.Publish(grant)
}

// PairGrantStreams and DeviceGrantStreams are the stream budgets of the two
// grant purposes a relay pairing mints. A pair grant authorizes the claim
// itself: it expires with the code and holds the claim's few streams. A
// device grant is long-lived and never expires; the relay caps streams per
// grant anyway.
const (
	PairGrantStreams   = 8
	DeviceGrantStreams = 16
)

// Service issues pairing codes, claims them into devices, verifies device
// tokens, and revokes devices.
type Service struct {
	store  *state.Store
	logger *slog.Logger
	limits Limits
	now    func() time.Time

	// grantsMu guards relayGrants: the daemon's relay leg swap installs a
	// fresh sink while the service is in flight, and a mint or claim must
	// not race the swap.
	grantsMu    sync.Mutex
	relayGrants GrantSink

	// pairMu guards the live pair-grant accounting: the grants this service
	// published and has not yet revoked, by grant ID, with their expiries.
	pairMu         sync.Mutex
	livePairGrants map[string]int64
}

// New builds the service.
func New(opts Options) *Service {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	limits := opts.Limits
	if limits.CodeTTL <= 0 {
		limits.CodeTTL = DefaultCodeTTL
	}
	if limits.MaxDevices <= 0 {
		limits.MaxDevices = DefaultMaxDevices
	}
	if limits.MaxOutstanding <= 0 {
		limits.MaxOutstanding = DefaultMaxOutstanding
	}
	if limits.NameLimit <= 0 {
		limits.NameLimit = DefaultNameLimit
	}
	return &Service{
		store:          opts.Store,
		logger:         opts.Logger,
		limits:         limits,
		now:            now,
		relayGrants:    opts.Grants,
		livePairGrants: make(map[string]int64),
	}
}

// Issued is one minted pairing code. The clear code exists here and in the
// response of the caller; the server keeps only its hash.
type Issued struct {
	Code      string
	ExpiresAt int64
}

// Issue mints one single-use code for minter, whose empty value names the
// local first pairing. Minting requires a paired device or local access; the
// caller has already authenticated.
func (s *Service) Issue(ctx context.Context, minter string) (*Issued, error) {
	now := s.nowMs()
	devices, err := s.store.CountActiveDevices(ctx)
	if err != nil {
		return nil, err
	}
	if devices >= s.limits.MaxDevices {
		return nil, fmt.Errorf("%w: %d active devices", ErrDeviceLimit, devices)
	}
	outstanding, err := s.store.CountOutstandingCodes(ctx, minter, now)
	if err != nil {
		return nil, err
	}
	if outstanding >= s.limits.MaxOutstanding {
		return nil, fmt.Errorf("%w: %d outstanding for %q", ErrCodeLimit, outstanding, minterName(minter))
	}

	code, raw, err := newSecret()
	if err != nil {
		return nil, err
	}
	expiresAt := now + s.limits.CodeTTL.Milliseconds()
	codeHash := hashHex(raw)
	// Over the relay, the pairing code is itself the pair ticket: the
	// claiming device presents it at the relay to open the connection it
	// redeems the code on. The grant is the code's hash, its expiry, and the
	// claim's stream budget. The grant registers before the code exists, so
	// a relay at its grant cap fails the mint cleanly: no grant, no code,
	// and the caller retries with the documented code-limit signal.
	if sink := s.grants(); sink != nil {
		if err := s.reservePairGrant(ctx, now); err != nil {
			return nil, err
		}
		grant := relayproto.Grant{
			ID:          grantIDForTicket(code),
			Hash:        relayproto.TicketHash(code),
			Purpose:     relayproto.PurposePair,
			ExpiresAtMS: expiresAt,
			MaxStreams:  PairGrantStreams,
		}
		if !publishGrant(ctx, sink, grant) {
			s.releasePairGrant(grant.ID)
			return nil, ErrRelayUnavailable
		}
		s.retainPairGrant(grant.ID, expiresAt)
		if err := s.store.InsertPairingCode(ctx, codeHash, minter, now, expiresAt); err != nil {
			s.relinquishPairGrant(grant.ID)
			return nil, err
		}
	} else if err := s.store.InsertPairingCode(ctx, codeHash, minter, now, expiresAt); err != nil {
		return nil, err
	}
	s.log(ctx, "pairing.code_issued", "device", minterName(minter))
	return &Issued{Code: code, ExpiresAt: expiresAt}, nil
}

// reservePairGrant reports whether the relay pairing may mint one more pair
// grant: the live pair grants this service holds, pruned of expired ones,
// must leave room beside the device grants the relay also holds. The budget
// reserves the configured device cap, not the current device count, so
// devices enrolled later cannot crowd the list past the cap. An exhausted
// budget fails the mint with the documented code limit, never with a
// credential that cannot work.
func (s *Service) reservePairGrant(ctx context.Context, now int64) error {
	budget := RelayMaxGrants - s.limits.MaxDevices
	if budget < 0 {
		budget = 0
	}
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	s.pruneExpiredPairGrantsLocked(now)
	if len(s.livePairGrants) >= budget {
		return fmt.Errorf("%w: the relay holds %d pair grants of the %d budgeted beside %d device grants",
			ErrCodeLimit, len(s.livePairGrants), budget, s.limits.MaxDevices)
	}
	return nil
}

// pruneExpiredPairGrantsLocked retires the accounting of pair grants past
// their expiry plus the relay's skew. Callers hold pairMu.
func (s *Service) pruneExpiredPairGrantsLocked(now int64) {
	for id, expiresAt := range s.livePairGrants {
		if now > expiresAt+pairGrantSkew.Milliseconds() {
			delete(s.livePairGrants, id)
		}
	}
}

// retainPairGrant counts a published pair grant as live until its claim or
// expiry.
func (s *Service) retainPairGrant(grantID string, expiresAt int64) {
	s.pairMu.Lock()
	s.livePairGrants[grantID] = expiresAt
	s.pairMu.Unlock()
}

// releasePairGrant drops the accounting of a pair grant that was never
// published.
func (s *Service) releasePairGrant(grantID string) {
	s.pairMu.Lock()
	delete(s.livePairGrants, grantID)
	s.pairMu.Unlock()
}

// relinquishPairGrant unpublishes a pair grant whose code never existed:
// the grant is revoked at the relay and the accounting drops it.
func (s *Service) relinquishPairGrant(grantID string) {
	s.releasePairGrant(grantID)
	if sink := s.grants(); sink != nil {
		sink.Revoke(grantID, false)
	}
}

// Claimed is one enrolled device with the credentials that authenticate it.
// The clear token and ticket exist here and in the response of the caller;
// the server keeps only their hashes. RelayTicket is the long-lived relay
// ticket, empty for a device paired over a direct link.
type Claimed struct {
	Device      *state.Device
	Token       string
	RelayTicket string
	RelayGrant  relayproto.Grant
}

// Claim redeems one code and enrolls the device it authorizes. The claim is
// atomic: a code enrolls at most one device, and an expired code enrolls
// none. The token is returned exactly once. Over the relay, the claim also
// mints the device's long-lived relay ticket, stores only its hash, spends
// the pair grant (streams kept), and registers the device grant.
func (s *Service) Claim(ctx context.Context, code, name string, metadata state.DeviceMetadata) (*Claimed, error) {
	raw, err := decodeSecret(code)
	if err != nil {
		return nil, ErrCodeInvalid
	}
	deviceName, err := normalizeName(name, s.limits.NameLimit)
	if err != nil {
		return nil, err
	}
	metadata = normalizeMetadata(metadata)

	token, tokenRaw, err := newSecret()
	if err != nil {
		return nil, err
	}
	relayTicket, relayHash, relayGrant := "", "", relayproto.Grant{}
	sink := s.grants()
	if sink != nil {
		relayTicket, _, err = newSecret()
		if err != nil {
			return nil, err
		}
		relayHash = hashStringHex(relayTicket)
		relayGrant = relayproto.Grant{
			ID:          grantIDForTicket(relayTicket),
			Hash:        relayproto.TicketHash(relayTicket),
			Purpose:     relayproto.PurposeDevice,
			ExpiresAtMS: 0,
			MaxStreams:  DeviceGrantStreams,
		}
		// The device grant registers before the code is consumed: a relay at
		// its grant cap fails the claim cleanly, with the code left
		// redeemable, instead of enrolling a device whose ticket can never
		// reach the relay.
		if !publishGrant(ctx, sink, relayGrant) {
			return nil, ErrRelayUnavailable
		}
	}
	device, err := s.store.ClaimPairing(ctx, hashHex(raw), deviceName, hashHex(tokenRaw), relayHash, metadata, s.nowMs())
	switch {
	case err == nil:
	case errors.Is(err, state.ErrPairingCodeUnknown):
		return nil, abandonClaim(s, relayGrant.ID, ErrCodeUnknown)
	case errors.Is(err, state.ErrPairingCodeUsed):
		return nil, abandonClaim(s, relayGrant.ID, ErrCodeUsed)
	case errors.Is(err, state.ErrPairingCodeExpired):
		return nil, abandonClaim(s, relayGrant.ID, ErrCodeExpired)
	default:
		return nil, abandonClaim(s, relayGrant.ID, err)
	}
	if sink := s.grants(); sink != nil {
		// The pair grant is spent: the claim rode one of its streams, so the
		// revocation keeps the streams open until the connection ends.
		pairID := grantIDForTicket(code)
		sink.Revoke(pairID, false)
		s.releasePairGrant(pairID)
	}
	s.log(ctx, "pairing.claimed", "device", device.ID, "name", device.Name)
	s.publishDevicesChanged(device.ID)
	return &Claimed{Device: device, Token: token, RelayTicket: relayTicket, RelayGrant: relayGrant}, nil
}

// abandonClaim unpublishes a claim's already-published device grant: the
// store commit failed, so no device row carries the ticket hash and the
// grant would be an orphan the next hello keeps alive. A nil grant ID means
// the claim never published one.
func abandonClaim(s *Service, relayGrantID string, err error) error {
	if sink := s.grants(); sink != nil && relayGrantID != "" {
		sink.Revoke(relayGrantID, false)
	}
	return err
}

// VerifyToken reports the ID of the active device the presented token
// authenticates. An empty ID with a nil error means no match: the token is
// malformed, unknown, or revoked. The comparison of the computed hash against
// the stored hash is constant time, and a miss still walks that comparison so
// the failure path does not leak which hashes exist.
func (s *Service) VerifyToken(ctx context.Context, presented string) (string, error) {
	raw, err := decodeSecret(presented)
	if err != nil {
		return "", nil
	}
	computed := sha256.Sum256(raw)
	device, err := s.store.DeviceByTokenHash(ctx, hex.EncodeToString(computed[:]))
	switch {
	case err == nil:
	case errors.Is(err, state.ErrNotFound):
		// Keep the compare path: the digest of a fixed stand-in.
		var dummy [32]byte
		subtle.ConstantTimeCompare(computed[:], dummy[:])
		return "", nil
	default:
		return "", err
	}
	stored, err := hex.DecodeString(device.TokenHash)
	if err != nil {
		return "", fmt.Errorf("pairing: stored token hash: %w", err)
	}
	if subtle.ConstantTimeCompare(computed[:], stored) != 1 {
		return "", nil
	}
	return device.ID, nil
}

// Devices lists every device, active and revoked, in creation order.
func (s *Service) Devices(ctx context.Context) ([]state.Device, error) {
	return s.store.ListDevices(ctx)
}

// Device reads one device by its ID, active or revoked.
func (s *Service) Device(ctx context.Context, id string) (*state.Device, error) {
	return s.store.DeviceByID(ctx, id)
}

// Revoke revokes one device and discards its token and relay ticket hashes.
// It reports whether the device existed; revoking an already-revoked device
// is a no-op that still reports it. A device that carried a relay ticket has
// its grant revoked with its streams closed.
func (s *Service) Revoke(ctx context.Context, id string) (bool, error) {
	relayGrantID := ""
	if s.relayGrants != nil {
		devices, err := s.store.ListDevices(ctx)
		if err != nil {
			return false, err
		}
		for i := range devices {
			if devices[i].ID == id && devices[i].RelayTicketHash != "" {
				relayGrantID = GrantIDForHexHash(devices[i].RelayTicketHash)
			}
		}
	}
	found, err := s.store.RevokeDevice(ctx, id)
	if err != nil {
		return false, err
	}
	if found {
		if sink := s.grants(); sink != nil && relayGrantID != "" {
			sink.Revoke(relayGrantID, true)
		}
		s.log(ctx, "device.revoked", "device", id)
		s.publishDevicesChanged(id)
	}
	return found, nil
}

// RenameDevice sets one device's display name and marks it manually named.
// It reports whether the device existed. Renaming is the one device-list
// mutation any paired device may perform, matching the revoke trust model; the
// daemon decides who may call it. A revoked device still takes the name.
func (s *Service) RenameDevice(ctx context.Context, id, name string) (bool, error) {
	deviceName, err := normalizeName(name, s.limits.NameLimit)
	if err != nil {
		return false, err
	}
	found, err := s.store.RenameDevice(ctx, id, deviceName)
	if err != nil {
		return false, err
	}
	if found {
		s.log(ctx, "device.renamed", "device", id)
		s.publishDevicesChanged(id)
	}
	return found, nil
}

// Delete removes one already-revoked device's row outright, so its list row
// never shows again. An active device does not delete: its row carries the
// token hash authentication answers against, and the revoke is what clears
// it — the caller revokes first, then deletes. It reports whether a revoked
// row existed.
func (s *Service) Delete(ctx context.Context, id string) (bool, error) {
	device, err := s.store.DeviceByID(ctx, id)
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if device.RevokedMs == 0 {
		return false, ErrDeviceActive
	}
	deleted, err := s.store.DeleteDevice(ctx, id)
	if err != nil {
		return false, err
	}
	if deleted {
		s.log(ctx, "device.deleted", "device", id)
		s.publishDevicesChanged(id)
	}
	return deleted, nil
}

// UpdateDeviceInfo replaces one device's reported metadata. A device reports
// its own facts: the daemon refuses a metadata update that names another
// device. It reports whether the device existed.
func (s *Service) UpdateDeviceInfo(ctx context.Context, id string, metadata state.DeviceMetadata) (bool, error) {
	metadata = normalizeMetadata(metadata)
	// Every client re-reports identical metadata on each StateLive transition;
	// an unchanged report writes nothing and broadcasts nothing so reconnects
	// cannot fan out into a device-list refetch storm.
	if existing, err := s.store.DeviceByID(ctx, id); err == nil && existing != nil {
		if existing.Metadata == metadata {
			return true, nil
		}
	}
	found, err := s.store.UpdateDeviceMetadata(ctx, id, metadata)
	if err != nil {
		return false, err
	}
	if found {
		s.publishDevicesChanged(id)
	}
	return found, nil
}

// publishDevicesChanged broadcasts a coarse transient invalidation on the
// global feed after a committed device-list mutation. Publishing never
// blocks the caller: state.Store.PublishTransient drops only a slow
// subscriber's queue, and a reconnected client refetches from its stamps.
func (s *Service) publishDevicesChanged(deviceID string) {
	raw, err := json.Marshal(protocol.DevicesChangedData{DeviceID: deviceID})
	if err != nil {
		return
	}
	s.store.PublishTransient(state.NewTransientEvent(protocol.EventDevicesChanged, "", "", protocol.EventVersion1, raw))
}

// normalizeName trims a claimed device name and applies the default and the
// rune limit.
func normalizeName(name string, limit int) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return DefaultDeviceName, nil
	}
	if utf8.RuneCountInString(name) > limit {
		return "", fmt.Errorf("%w: %d runes", ErrNameTooLong, utf8.RuneCountInString(name))
	}
	return name, nil
}

// metadataCaps bound each reported fact in runes, matching the openapi
// maxLengths. The wire layer refuses longer values on a typed field, so the
// caps here are the defense of the untyped path.
const (
	metadataOsCap      = 32
	metadataVersionCap = 32
	metadataArchCap    = 16
	metadataHostCap    = 255
	metadataModelCap   = 128
	metadataAppCap     = 64
)

// knownClientKinds are the client kinds the protocol names. A fact that is
// display-only must not break enrollment, so an unknown kind stores plain.
var knownClientKinds = map[string]bool{"desktop": true, "mobile": true, "sdk": true}

// normalizeMetadata trims and caps each reported fact. Metadata is display
// only, so nothing here fails: an unusable value becomes empty, and an
// unknown client kind stores plain.
func normalizeMetadata(metadata state.DeviceMetadata) state.DeviceMetadata {
	metadata.Os = capField(metadata.Os, metadataOsCap)
	metadata.OsVersion = capField(metadata.OsVersion, metadataVersionCap)
	metadata.Arch = capField(metadata.Arch, metadataArchCap)
	metadata.Hostname = capField(metadata.Hostname, metadataHostCap)
	metadata.Model = capField(metadata.Model, metadataModelCap)
	metadata.AppVersion = capField(metadata.AppVersion, metadataAppCap)
	if !knownClientKinds[metadata.ClientKind] {
		metadata.ClientKind = ""
	}
	return metadata
}

// capField trims one reported fact to its rune cap.
func capField(value string, limit int) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	runes := []rune(value)
	if len(runes) > limit {
		return string(runes[:limit])
	}
	return value
}

// newSecret returns 32 random bytes and their base64url form without padding.
func newSecret() (string, []byte, error) {
	raw := make([]byte, secretBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, fmt.Errorf("pairing: generate secret: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), raw, nil
}

// decodeSecret decodes a presented code or token: exactly 32 bytes of
// base64url without padding. Anything else fails closed.
func decodeSecret(value string) ([]byte, error) {
	if len(value) != secretLen {
		return nil, ErrCodeInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(raw) != secretBytes {
		return nil, ErrCodeInvalid
	}
	return raw, nil
}

// hashHex is the lowercase hex SHA-256 of the secret's bytes. The server
// stores only this.
func hashHex(decoded []byte) string {
	sum := sha256.Sum256(decoded)
	return hex.EncodeToString(sum[:])
}

// hashStringHex is the lowercase hex SHA-256 of a secret's string form.
// Relay tickets are compared by the hash of the presented string, so the
// stored hash is the string's digest, not the decoded bytes'.
func hashStringHex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// GrantIDForHexHash derives the grant ID stored next to one ticket's hex
// hash: grt_ plus the first 22 base64url characters of the digest. An empty
// string means the hash was not a SHA-256 digest. The server mints grant IDs
// this way so a grant can be revoked from the stored hash alone.
func GrantIDForHexHash(hexHash string) string {
	raw, err := hex.DecodeString(hexHash)
	if err != nil || len(raw) != 32 {
		return ""
	}
	var hash relayproto.Hash
	copy(hash[:], raw)
	return relayproto.PrefixGrant + relayproto.EncodeHash(hash)[:22]
}

// grantIDForTicket is grantIDForHexHash of a ticket's string hash, the ID a
// freshly minted ticket gets before it is stored.
func grantIDForTicket(ticket string) string {
	return relayproto.PrefixGrant + relayproto.EncodeHash(relayproto.TicketHash(ticket))[:22]
}

// nowMs is the clock in Unix milliseconds.
func (s *Service) nowMs() int64 {
	return s.now().UnixMilli()
}

// minterName names the minting principal in events; the local first pairing
// has no device.
func minterName(minter string) string {
	if minter == "" {
		return "local"
	}
	return minter
}

func (s *Service) log(ctx context.Context, event string, attrs ...any) {
	args := append([]any{"event", event}, attrs...)
	s.logger.InfoContext(ctx, "security event", args...)
}
