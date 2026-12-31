package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/auth"
	"github.com/ijkzen/artemis/internal/pairing"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
	"os"
	"strings"
)

// errPairingUnavailable is the uniform answer of every pairing and device
// route when no service could be built.
func errPairingUnavailable() error {
	return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
		"pairing_unavailable", "pairing is not available in this build")
}

// minterLabel names the minting principal in security events; the local
// first pairing has no device.
func minterLabel(deviceID string) string {
	if deviceID == "" {
		return permission.LocalActor
	}
	return deviceID
}

// CreatePairing implements POST /api/v1/pair. It mints one single-use code
// and returns it with the server identity, the certificate fingerprint, the
// typed server link, and the ready-made artemis://pair payload. The optional
// body picks the flavor: `direct` forces the direct link and payload even on
// a relay-configured server, `relay` requires the relay stanza. Without a
// body the server's configured pair_link decides.
func (h *Handler) CreatePairing(ctx context.Context, req protocol.OptCreatePairingRequest) (*protocol.PairingGrant, error) {
	if h.pairing == nil {
		return nil, errPairingUnavailable()
	}
	flavor := pairingFlavor(req)
	relayLink, _ := h.relayState()
	if flavor == pairingFlavorRelay && relayLink == nil {
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"relay_not_configured", "the server has no relay stanza")
	}
	minter := auth.DeviceIDFrom(ctx)
	issued, err := h.pairing.Issue(ctx, minter)
	switch {
	case err == nil:
	case errors.Is(err, pairing.ErrDeviceLimit):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"device_limit", "the server has reached its device limit")
	case errors.Is(err, pairing.ErrCodeLimit):
		return nil, apierr.New(http.StatusTooManyRequests, apierr.TypeTooManyRequests,
			"pairing_code_limit", "too many outstanding pairing codes")
	case errors.Is(err, pairing.ErrRelayUnavailable):
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"pairing_relay_unavailable", "the relay cannot accept another pairing right now")
	default:
		return nil, err
	}

	grant := &protocol.PairingGrant{
		Code:      issued.Code,
		ExpiresAt: issued.ExpiresAt,
		Server:    h.serverIdentity(),
		Link:      h.serverLink(flavor),
	}
	// Every flavor that answers carries its payload: the direct flavors the
	// server's own link, the relay flavors the version 2 relay payload with
	// the relay's connection path.
	if link, err := h.pairLink(issued.Code, flavor); err != nil {
		// A server that reports no endpoint has no network pairing; the
		// mint still answers, without the payload.
		h.logger.WarnContext(ctx, "daemon: build pairing payload", "error", err)
	} else if link != "" {
		grant.PairLink = protocol.NewOptString(link)
	}
	h.security("pairing.code_issued", "device", minterLabel(minter))
	return grant, nil
}

// Pairing flavors a mint may request. The empty flavor keeps the server's
// configured pair_link.
const (
	pairingFlavorNone   = ""
	pairingFlavorDirect = "direct"
	pairingFlavorRelay  = "relay"
)

// pairingFlavor reads the mint body's link choice. A body that names neither
// flavor keeps the configured default, and an unknown value is refused: the
// flavor decides which credentials a new device is told to trust.
func pairingFlavor(req protocol.OptCreatePairingRequest) string {
	if !req.Set {
		return pairingFlavorNone
	}
	switch req.Value.Link.Or("") {
	case protocol.CreatePairingRequestLinkDirect:
		return pairingFlavorDirect
	case protocol.CreatePairingRequestLinkRelay:
		return pairingFlavorRelay
	default:
		return pairingFlavorNone
	}
}

// ClaimPairing implements POST /api/v1/pair/claim, the only unauthenticated
// state-changing route. The presented code is claimed atomically: a second
// claim of the same code fails, an expired code never enrolls, and the token
// is returned exactly once.
func (h *Handler) ClaimPairing(ctx context.Context, req *protocol.ClaimPairingRequest) (*protocol.PairingClaim, error) {
	if h.pairing == nil {
		return nil, errPairingUnavailable()
	}
	if req == nil {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "invalid request body")
	}
	// The per-code limiter sees every attempt, valid or not: a captured
	// screenshot cannot be replayed faster than the bucket allows.
	sum := sha256.Sum256([]byte(req.Code))
	if !h.codeLimiter.Allow(hex.EncodeToString(sum[:])) {
		return nil, apierr.New(http.StatusTooManyRequests, apierr.TypeTooManyRequests,
			"too_many_requests", "too many pairing attempts for this code")
	}

	claimed, err := h.pairing.Claim(ctx, req.Code, req.Name.Or(""), deviceMetadataFromRequest(req.Device))
	switch {
	case err == nil:
	case errors.Is(err, pairing.ErrCodeInvalid):
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"pairing_code_invalid", "the pairing code is malformed")
	case errors.Is(err, pairing.ErrCodeExpired):
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"pairing_code_expired", "the pairing code has expired")
	case errors.Is(err, pairing.ErrCodeUnknown):
		return nil, apierr.New(http.StatusNotFound, apierr.TypeNotFound,
			"pairing_code_unknown", "no pairing code with that value was minted")
	case errors.Is(err, pairing.ErrCodeUsed):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"pairing_code_used", "the pairing code has already been redeemed")
	case errors.Is(err, pairing.ErrNameTooLong):
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"pairing_name_too_long", "the device name is too long")
	case errors.Is(err, pairing.ErrRelayUnavailable):
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"pairing_relay_unavailable", "the relay cannot accept another pairing right now")
	default:
		return nil, err
	}

	h.security("pairing.claimed", "device", claimed.Device.ID, "name", claimed.Device.Name)
	claim := &protocol.PairingClaim{
		Device: toDevice(claimed.Device),
		Token:  claimed.Token,
		Server: h.serverIdentity(),
		Link:   h.serverLink(pairingFlavorNone),
	}
	// The long-lived device ticket rides only a relay pairing; a direct
	// pairing leaves the field unset.
	if claimed.RelayTicket != "" {
		claim.RelayTicket = protocol.NewOptString(claimed.RelayTicket)
	}
	return claim, nil
}

// ListDevices implements GET /api/v1/devices.
func (h *Handler) ListDevices(ctx context.Context) (*protocol.DeviceList, error) {
	if h.pairing == nil {
		return nil, errPairingUnavailable()
	}
	devices, err := h.pairing.Devices(ctx)
	if err != nil {
		return nil, err
	}
	list := &protocol.DeviceList{Items: make([]protocol.Device, len(devices))}
	for i := range devices {
		list.Items[i] = toDevice(&devices[i])
	}
	return list, nil
}

// RevokeDevice implements DELETE /api/v1/devices/{id}. The first delete of
// an active device revokes it; the delete of an already-revoked device
// removes its row outright, so the list it cluttered loses it for good.
func (h *Handler) RevokeDevice(ctx context.Context, params protocol.RevokeDeviceParams) error {
	if h.pairing == nil {
		return errPairingUnavailable()
	}
	device, err := h.pairing.Device(ctx, string(params.ID))
	switch {
	case err == nil && device.RevokedMs != 0:
		deleted, err := h.pairing.Delete(ctx, string(params.ID))
		if err != nil {
			return err
		}
		if !deleted {
			return errDeviceNotFound()
		}
		h.security("device.deleted", "device", string(params.ID), "actor", h.actorFor(ctx))
		return nil
	case err == nil:
		if _, err := h.pairing.Revoke(ctx, string(params.ID)); err != nil {
			return err
		}
		h.security("device.revoked", "device", string(params.ID), "actor", h.actorFor(ctx))
		return nil
	default:
		return errDeviceNotFound()
	}
}

// UpdateDevice implements PATCH /api/v1/devices/{id}: rename a device, or
// refresh the calling device's own metadata. Rename follows the revoke
// trust model — any paired device may rename any device, the local token
// may rename any device — while metadata is self-reported and is refused
// for any device other than the caller's.
func (h *Handler) UpdateDevice(ctx context.Context, req *protocol.UpdateDeviceRequest, params protocol.UpdateDeviceParams) (*protocol.Device, error) {
	if h.pairing == nil {
		return nil, errPairingUnavailable()
	}
	if req == nil || (!req.Name.Set && !req.Device.Set) {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "invalid request body")
	}
	if req.Device.Set {
		caller := auth.DeviceIDFrom(ctx)
		if caller == "" || caller != string(params.ID) {
			return nil, apierr.New(http.StatusForbidden, apierr.TypeForbidden,
				"device_metadata_forbidden", "a device reports only its own metadata")
		}
	}
	if req.Name.Set {
		found, err := h.pairing.RenameDevice(ctx, string(params.ID), req.Name.Value)
		switch {
		case err == nil:
		case errors.Is(err, pairing.ErrNameTooLong):
			return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
				"device_name_invalid", "the device name is empty or too long")
		default:
			return nil, err
		}
		if !found {
			return nil, errDeviceNotFound()
		}
	}
	if req.Device.Set {
		found, err := h.pairing.UpdateDeviceInfo(ctx, string(params.ID), wireMetadataToState(req.Device.Value))
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, errDeviceNotFound()
		}
	}
	device, err := h.pairing.Device(ctx, string(params.ID))
	if err != nil {
		return nil, err
	}
	out := toDevice(device)
	h.security("device.updated", "device", string(params.ID),
		"actor", h.actorFor(ctx), "name", req.Name.Set, "metadata", req.Device.Set)
	return &out, nil
}

// errDeviceNotFound is the device routes' missing row.
func errDeviceNotFound() error {
	return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
		"device_not_found", "device not found")
}

// deviceMetadataFromRequest lowers a claim request's optional metadata into
// the store shape. An unset object reports nothing.
func deviceMetadataFromRequest(req protocol.OptDeviceMetadata) state.DeviceMetadata {
	if !req.Set {
		return state.DeviceMetadata{}
	}
	return wireMetadataToState(req.Value)
}

// wireMetadataToState lowers the wire metadata into the store shape.
func wireMetadataToState(value protocol.DeviceMetadata) state.DeviceMetadata {
	return state.DeviceMetadata{
		Os:         value.Os.Or(""),
		OsVersion:  value.OsVersion.Or(""),
		Arch:       value.Arch.Or(""),
		Hostname:   value.Hostname.Or(""),
		Model:      value.Model.Or(""),
		AppVersion: value.AppVersion.Or(""),
		ClientKind: string(value.ClientKind.Or("")),
	}
}

// stateMetadataToWire lifts the stored metadata into the wire shape.
func stateMetadataToWire(value state.DeviceMetadata) protocol.DeviceMetadata {
	return protocol.DeviceMetadata{
		Os:         protocol.NewOptString(value.Os),
		OsVersion:  protocol.NewOptString(value.OsVersion),
		Arch:       protocol.NewOptString(value.Arch),
		Hostname:   protocol.NewOptString(value.Hostname),
		Model:      protocol.NewOptString(value.Model),
		AppVersion: protocol.NewOptString(value.AppVersion),
		ClientKind: protocol.NewOptDeviceMetadataClientKind(protocol.DeviceMetadataClientKind(value.ClientKind)),
	}
}

// toDevice renders a stored device for the wire. The token hash is never
// exposed.
func toDevice(device *state.Device) protocol.Device {
	out := protocol.Device{
		ID:         protocol.ID(device.ID),
		Name:       device.Name,
		NameCustom: protocol.NewOptBool(device.NameCustom),
		CreatedAt:  device.CreatedMs,
	}
	if device.RevokedMs != 0 {
		out.RevokedAt = protocol.NewOptInt64(device.RevokedMs)
	}
	if device.Metadata != (state.DeviceMetadata{}) {
		out.Metadata = protocol.NewOptDeviceMetadata(stateMetadataToWire(device.Metadata))
	}
	return out
}

// serverIdentity is the identity a pairing response carries so the minting
// client can build the QR payload and the claiming client can confirm the
// fingerprint before it stores the token.
func (h *Handler) serverIdentity() protocol.ServerIdentity {
	_, meta := h.relayState()
	return protocol.ServerIdentity{
		Endpoint:        parseURL(h.endpoint),
		ProtocolVersion: meta.ProtocolVersion,
		ServerVersion:   meta.ServerVersion,
		Fingerprint:     meta.Fingerprint,
	}
}

// serverLink is the typed connection path the client stores, fixed at
// pairing. A server with a relay stanza offers the relay link — with the
// relay's public URL as the endpoint and the relay ID naming the server at
// it — unless pairing was configured direct; without a stanza it pairs
// direct over its own endpoint. A mint that explicitly asked for the direct
// flavor always gets the direct link, even on a relay-configured server.
func (h *Handler) serverLink(flavor string) protocol.ServerLink {
	relayLink, _ := h.relayState()
	if flavor != pairingFlavorRelay && (flavor == pairingFlavorDirect || relayLink == nil) {
		return protocol.ServerLink{
			Kind:     protocol.ServerLinkKindDirect,
			Endpoint: parseURL(h.endpoint),
		}
	}
	return *relayLink
}

// pairLink renders the artemis://pair QR and deep-link payload from the
// minted code. An empty endpoint yields no payload: a server without a
// listener has no network pairing. The payload names this server — its
// hostname — so the joining client's saved entry reads the server it
// reaches. A relay-configured server pairs through its relay by default,
// and the payload carries the relay's public URL and the relay ID naming
// this server, so the joining device dials the relay with the code as its
// ticket instead of sharing the pair out of band. A mint that explicitly
// asked for the direct flavor carries the direct payload even on a
// relay-configured server.
func (h *Handler) pairLink(code, flavor string) (string, error) {
	if h.endpoint == "" {
		return "", nil
	}
	major, ok := protocol.MajorVersion(h.meta.ProtocolVersion)
	if !ok {
		return "", errors.New("daemon: meta carries no protocol major")
	}
	relayLink, meta := h.relayState()
	if relayLink != nil && flavor != pairingFlavorDirect {
		return protocol.FormatPairLink(protocol.PairingPayload{
			Version:       protocol.PairLinkVersion,
			Endpoint:      h.endpoint,
			Code:          code,
			Fingerprint:   meta.Fingerprint,
			ProtocolMajor: major,
			RelayURL:      relayLink.Endpoint.String(),
			RelayID:       relayLink.RelayId.Or(""),
			ServerName:    serverName(),
		})
	}
	return protocol.FormatPairLink(protocol.PairingPayload{
		Version:       protocol.PairLinkVersion,
		Endpoint:      h.endpoint,
		Code:          code,
		Fingerprint:   h.relayStateMeta().Fingerprint,
		ProtocolMajor: major,
		ServerName:    serverName(),
	})
}

// serverName is the display name the pairing payload carries: the server
// host's own hostname, or the app's name when the host reports none.
func serverName() string {
	name, err := os.Hostname()
	if err != nil || strings.TrimSpace(name) == "" {
		return "artemis"
	}
	return strings.TrimSpace(name)
}

func parseURL(raw string) url.URL {
	parsed, err := url.Parse(raw)
	if err != nil {
		return url.URL{}
	}
	return *parsed
}

// pairPath and pairClaimPath are the routes the per-IP limiter covers.
const (
	pairPath      = "/api/v1/pair"
	pairClaimPath = auth.PairClaimPath
)

// limitPair wraps the pairing routes with the per-IP limiter: minting is
// authenticated but still bounded, and the claim is the only public
// state-changing route.
func limitPair(next http.Handler, limiter *rateLimiter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || (r.URL.Path != pairPath && r.URL.Path != pairClaimPath) {
			next.ServeHTTP(w, r)
			return
		}
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		if !limiter.Allow(host) {
			w.Header().Set("Retry-After", "1")
			apierr.Write(w, apierr.New(http.StatusTooManyRequests, apierr.TypeTooManyRequests,
				"too_many_requests", "too many pairing attempts"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
