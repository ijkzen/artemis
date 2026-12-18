package sdk

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// pairClaimPath is the pairing-code claim route of the API.
const pairClaimPath = "/api/v1/pair/claim"

// ProbeResult is the identity a server presents before pairing. The caller
// shows it for confirmation; the fingerprint is the pin to store.
type ProbeResult struct {
	Endpoint         string
	ProtocolVersion  string
	ServerVersion    string
	Fingerprint      string
	MinClientVersion string
	Capabilities     []string
}

// Probe reports a server's identity and certificate fingerprint without
// authenticating: GET /meta over pinned TLS. The pin comes from the pairing
// payload, which the caller validated before any network call; a certificate
// that does not match it, or a /meta that names a different fingerprint,
// fails as a terminal pin mismatch. There is no insecure-TLS option.
func Probe(ctx context.Context, endpoint string, pin [32]byte) (*ProbeResult, error) {
	client, err := pinnedPairClient(pin)
	if err != nil {
		return nil, err
	}
	meta, err := getMeta(ctx, client, endpoint)
	if err != nil {
		return nil, err
	}
	if err := checkPairFingerprint(meta.Fingerprint, pin); err != nil {
		return nil, err
	}
	capabilities := append([]string(nil), meta.Capabilities...)
	return &ProbeResult{
		Endpoint:         strings.TrimRight(strings.TrimSpace(endpoint), "/"),
		ProtocolVersion:  meta.ProtocolVersion,
		ServerVersion:    meta.ServerVersion,
		Fingerprint:      meta.Fingerprint,
		MinClientVersion: meta.MinClientVersion,
		Capabilities:     capabilities,
	}, nil
}

// PairOptions configures a pairing claim.
type PairOptions struct {
	// Name is the device name the server lists. Empty names the device
	// server-side.
	Name string
	// Device is the device metadata the claim reports: the server keeps it
	// for its device list. Nil reports nothing.
	Device *protocol.DeviceMetadata
	// UserAgent is sent with the claim request when non-empty.
	UserAgent string
	// Transport, when set, carries the claim request: a relay pairing rides
	// the SDK's relay transport with the pairing code as its ticket, and the
	// endpoint is the relay's https base. Nil claims over pinned TLS to the
	// endpoint directly.
	Transport http.RoundTripper
}

// DeviceInfo is the enrolled device identity.
type DeviceInfo struct {
	ID        protocol.ID
	Name      string
	CreatedAt int64
}

// ServerInfo is the server identity the claim carried, verified against the
// pin before any credential is returned.
type ServerInfo struct {
	Endpoint        string
	ProtocolVersion string
	ServerVersion   string
	Fingerprint     string
}

// LinkInfo is the typed server link the client stores, fixed at pairing.
type LinkInfo struct {
	Kind     protocol.ServerLinkKind
	Endpoint string
	// RelayID names the server at the relay when the kind is relay.
	RelayID string
}

// PairResult is the credential bundle of one pairing. Token is returned once
// and is the caller's to store in the platform secret store; RelayTicket is
// the long-lived transport credential for a relay link, stored beside it.
// The SDK keeps no token, registry, or session state.
type PairResult struct {
	Device      DeviceInfo
	Token       string
	Server      ServerInfo
	Link        LinkInfo
	RelayTicket string
}

// Pair redeems one single-use pairing code and returns the device
// credentials. A reused code is an *APIError with the server's code
// (pairing_code_used); an expired one (pairing_code_expired). The claim
// response's fingerprint must match the pin before any credential is
// returned, so a man in the middle cannot hand out a token for a server the
// caller never pinned. With PairOptions.Transport set the claim rides that
// transport — a relay pairing presents the code as its relay ticket — and
// the returned bundle carries the long-lived relay ticket beside the token.
func Pair(ctx context.Context, endpoint string, pin [32]byte, code string, opts PairOptions) (*PairResult, error) {
	var client *http.Client
	if opts.Transport != nil {
		client = &http.Client{Transport: opts.Transport}
	} else {
		var err error
		client, err = pinnedPairClient(pin)
		if err != nil {
			return nil, err
		}
	}

	body := protocol.ClaimPairingRequest{Code: code}
	if opts.Name != "" {
		body.Name = protocol.NewOptString(opts.Name)
	}
	if opts.Device != nil {
		body.Device = protocol.NewOptDeviceMetadata(*opts.Device)
	}
	encoder := new(jx.Encoder)
	body.Encode(encoder)
	raw := encoder.Bytes()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(strings.TrimSpace(endpoint), "/")+pairClaimPath, bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("sdk: build pairing claim: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if opts.UserAgent != "" {
		req.Header.Set("User-Agent", opts.UserAgent)
	}

	resp, err := client.Do(req)
	if err != nil {
		var pinErr *clientkit.PinMismatchError
		if errors.As(err, &pinErr) {
			return nil, &PinMismatchError{Expected: pinErr.Expected, Actual: pinErr.Actual}
		}
		return nil, fmt.Errorf("sdk: pairing claim: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusCreated {
		if resp.StatusCode == http.StatusUpgradeRequired {
			return nil, &IncompatibleError{
				ClientProtocol: protocol.ProtocolVersion,
				Reason:         clientkit.APIErrorFromResponse(resp).Message,
			}
		}
		return nil, toAPIError(clientkit.APIErrorFromResponse(resp))
	}

	var claim protocol.PairingClaim
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMetaBytes)).Decode(&claim); err != nil {
		return nil, fmt.Errorf("sdk: decode pairing claim: %w", err)
	}
	if err := checkPairFingerprint(claim.Server.Fingerprint, pin); err != nil {
		return nil, err
	}
	return &PairResult{
		Device: DeviceInfo{
			ID:        claim.Device.ID,
			Name:      claim.Device.Name,
			CreatedAt: claim.Device.CreatedAt,
		},
		Token: claim.Token,
		Server: ServerInfo{
			Endpoint:        claim.Server.Endpoint.String(),
			ProtocolVersion: claim.Server.ProtocolVersion,
			ServerVersion:   claim.Server.ServerVersion,
			Fingerprint:     claim.Server.Fingerprint,
		},
		Link: LinkInfo{
			Kind:     claim.Link.Kind,
			Endpoint: claim.Link.Endpoint.String(),
			RelayID:  claim.Link.RelayId.Or(""),
		},
		RelayTicket: claim.RelayTicket.Or(""),
	}, nil
}

// pinnedPairClient builds the plain pinned-TLS client the pairing flow uses:
// it sends no Authorization header, because the claim is the only
// unauthenticated state-changing route and the code is its credential.
func pinnedPairClient(pin [32]byte) (*http.Client, error) {
	if pin == ([32]byte{}) {
		return nil, fmt.Errorf("sdk: a certificate pin is required; there is no insecure-TLS option")
	}
	return clientkit.PinnedHTTPClient(pin), nil
}

// getMeta performs the unauthenticated GET /meta with the given client.
func getMeta(ctx context.Context, client *http.Client, endpoint string) (*protocol.Meta, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimRight(strings.TrimSpace(endpoint), "/")+"/meta", nil)
	if err != nil {
		return nil, fmt.Errorf("sdk: build handshake request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		var pinErr *clientkit.PinMismatchError
		if errors.As(err, &pinErr) {
			return nil, &PinMismatchError{Expected: pinErr.Expected, Actual: pinErr.Actual}
		}
		return nil, fmt.Errorf("sdk: handshake with %s: %w", endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUpgradeRequired {
			return nil, &IncompatibleError{
				ClientProtocol: protocol.ProtocolVersion,
				Reason:         clientkit.APIErrorFromResponse(resp).Message,
			}
		}
		return nil, toAPIError(clientkit.APIErrorFromResponse(resp))
	}

	var meta protocol.Meta
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMetaBytes)).Decode(&meta); err != nil {
		return nil, fmt.Errorf("sdk: decode server metadata: %w", err)
	}
	return &meta, nil
}

// checkPairFingerprint verifies the fingerprint a pairing response carries
// against the pin in constant time.
func checkPairFingerprint(reported string, pin [32]byte) error {
	parsed, err := protocol.ParseFingerprint(reported)
	if err != nil {
		return fmt.Errorf("sdk: pairing response carries an invalid certificate fingerprint")
	}
	if subtle.ConstantTimeCompare(parsed[:], pin[:]) != 1 {
		return &PinMismatchError{
			Expected: protocol.FormatFingerprint(pin),
			Actual:   reported,
		}
	}
	return nil
}
