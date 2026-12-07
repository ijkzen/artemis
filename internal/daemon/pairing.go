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
// typed server link, and the ready-made artemis://pair payload.
func (h *Handler) CreatePairing(ctx context.Context) (*protocol.PairingGrant, error) {
	if h.pairing == nil {
		return nil, errPairingUnavailable()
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
		Link:      h.serverLink(),
	}
	if link, err := h.pairLink(issued.Code); err != nil {
		// A server that reports no endpoint has no network pairing; the mint
		// still answers, without the payload.
		h.logger.WarnContext(ctx, "daemon: build pairing payload", "error", err)
	} else if link != "" {
		grant.PairLink = protocol.NewOptString(link)
	}
	h.security("pairing.code_issued", "device", minterLabel(minter))
	return grant, nil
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

	claimed, err := h.pairing.Claim(ctx, req.Code, req.Name.Or(""))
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
		Link:   h.serverLink(),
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

// RevokeDevice implements DELETE /api/v1/devices/{id}.
func (h *Handler) RevokeDevice(ctx context.Context, params protocol.RevokeDeviceParams) error {
	if h.pairing == nil {
		return errPairingUnavailable()
	}
	found, err := h.pairing.Revoke(ctx, string(params.ID))
	if err != nil {
		return err
	}
	if !found {
		return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
			"device_not_found", "device not found")
	}
	h.security("device.revoked", "device", string(params.ID), "actor", h.actorFor(ctx))
	return nil
}

// toDevice renders a stored device for the wire. The token hash is never
// exposed.
func toDevice(device *state.Device) protocol.Device {
	out := protocol.Device{
		ID:        protocol.ID(device.ID),
		Name:      device.Name,
		CreatedAt: device.CreatedMs,
	}
	if device.RevokedMs != 0 {
		out.RevokedAt = protocol.NewOptInt64(device.RevokedMs)
	}
	return out
}

// serverIdentity is the identity a pairing response carries so the minting
// client can build the QR payload and the claiming client can confirm the
// fingerprint before it stores the token.
func (h *Handler) serverIdentity() protocol.ServerIdentity {
	return protocol.ServerIdentity{
		Endpoint:        parseURL(h.endpoint),
		ProtocolVersion: h.meta.ProtocolVersion,
		ServerVersion:   h.meta.ServerVersion,
		Fingerprint:     h.meta.Fingerprint,
	}
}

// serverLink is the typed connection path the client stores, fixed at
// pairing. A server with a relay stanza offers the relay link — with the
// relay's public URL as the endpoint and the relay ID naming the server at
// it — unless pairing was configured direct; without a stanza it pairs
// direct over its own endpoint.
func (h *Handler) serverLink() protocol.ServerLink {
	if h.relayLink != nil {
		return *h.relayLink
	}
	return protocol.ServerLink{
		Kind:     protocol.ServerLinkKindDirect,
		Endpoint: parseURL(h.endpoint),
	}
}

// pairLink renders the artemis://pair QR and deep-link payload from the
// minted code. An empty endpoint yields no payload: a server without a
// listener has no network pairing. A relay pairing yields none either: the
// payload's five fields cannot carry the relay address, so a relay pairing
// shares the code and the typed link out of band.
func (h *Handler) pairLink(code string) (string, error) {
	if h.endpoint == "" || h.relayLink != nil {
		return "", nil
	}
	major, ok := protocol.MajorVersion(h.meta.ProtocolVersion)
	if !ok {
		return "", errors.New("daemon: meta carries no protocol major")
	}
	return protocol.FormatPairLink(protocol.PairingPayload{
		Version:       protocol.PairLinkVersion,
		Endpoint:      h.endpoint,
		Code:          code,
		Fingerprint:   h.meta.Fingerprint,
		ProtocolMajor: major,
	})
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
