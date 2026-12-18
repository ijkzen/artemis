package protocol

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// PairLinkVersion is the current version of the artemis://pair payload. A
// client refuses a payload whose version it does not understand; version 1
// links stay parseable and pair direct, the way every client before the
// relay payload minted them.
const PairLinkVersion = 2

// PairLinkScheme and PairLinkHost form the fixed head of the payload:
// "artemis://pair?…".
const (
	PairLinkScheme = "artemis"
	PairLinkHost   = "pair"
)

// pairingCodePattern is the wire shape of a 32-byte base64url code without
// padding.
var pairingCodePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// PairingPayload is the QR and deep-link document one device hands to another
// so it can pair: the endpoint to reach, the code to redeem there, the
// certificate fingerprint to pin, and the protocol major to require. A
// version 2 payload may carry a relay pairing's connection path: the relay's
// public URL and the ID naming the server at it, with the claim riding the
// relay and the code as its ticket.
type PairingPayload struct {
	// Version is the payload format version.
	Version int
	// Endpoint is the HTTPS base URL of the server. There is no plain-HTTP
	// endpoint: the server always speaks TLS, so the pinned fingerprint the
	// payload carries can only refer to an https listener. A relay pairing
	// still names the server here — its identity, and the direct fallback —
	// while the connection itself rides RelayURL.
	Endpoint string
	// Code is the single-use pairing code.
	Code string
	// Fingerprint is the canonical sha256: certificate fingerprint to pin.
	Fingerprint string
	// ProtocolMajor is the wire protocol major the server must speak.
	ProtocolMajor int
	// RelayURL is the relay's public ws:// or wss:// URL, present when the
	// payload pairs over the relay.
	RelayURL string
	// RelayID names the server at the relay, present beside RelayURL.
	RelayID string
}

// OverRelay reports whether the payload pairs through a relay.
func (p PairingPayload) OverRelay() bool {
	return p.RelayURL != ""
}

// FormatPairLink renders the payload as its canonical artemis://pair URL. It
// fails on a payload a client would reject, so a server never advertises a
// link that cannot pair.
func FormatPairLink(payload PairingPayload) (string, error) {
	if payload.Version != PairLinkVersion && payload.Version != 1 {
		return "", fmt.Errorf("protocol: unsupported pair-link version %d", payload.Version)
	}
	if payload.ProtocolMajor <= 0 {
		return "", fmt.Errorf("protocol: pair-link protocol major must be positive")
	}
	if !pairingCodePattern.MatchString(payload.Code) {
		return "", fmt.Errorf("protocol: pair-link code is not a 32-byte base64url value")
	}
	if !ValidFingerprint(payload.Fingerprint) {
		return "", fmt.Errorf("protocol: pair-link fingerprint is not canonical")
	}
	endpoint, err := parsePairEndpoint(payload.Endpoint)
	if err != nil {
		return "", err
	}
	overRelay := payload.Version == PairLinkVersion && payload.OverRelay()
	if payload.OverRelay() && payload.Version != PairLinkVersion {
		return "", fmt.Errorf("protocol: pair-link version %d cannot carry the relay", payload.Version)
	}
	var relayID string
	if overRelay {
		if !relayproto.ValidRelayID(payload.RelayID) {
			return "", fmt.Errorf("protocol: pair-link relay ID is not a rly_ identity")
		}
		if _, err := parseRelayEndpoint(payload.RelayURL); err != nil {
			return "", err
		}
		relayID = payload.RelayID
	}

	values := url.Values{}
	values.Set("version", strconv.Itoa(payload.Version))
	values.Set("endpoint", endpoint)
	values.Set("code", payload.Code)
	values.Set("fingerprint", payload.Fingerprint)
	values.Set("protocol", strconv.Itoa(payload.ProtocolMajor))
	if overRelay {
		values.Set("relay", "1")
		values.Set("relayURL", payload.RelayURL)
		values.Set("relayID", relayID)
	}
	return (&url.URL{
		Scheme:   PairLinkScheme,
		Host:     PairLinkHost,
		RawQuery: values.Encode(),
	}).String(), nil
}

// ErrPairLinkInvalid reports a deep link that is not a well-formed
// artemis://pair payload. Validation happens before any network call.
var ErrPairLinkInvalid = errors.New("protocol: invalid artemis://pair link")

// ParsePairLink parses and validates an artemis://pair link strictly: the
// fixed head, exactly the documented fields in canonical form — five for a
// direct pairing, eight for a relay pairing — an HTTPS-only endpoint with an
// explicit port, a canonical sha256: fingerprint, a 32-byte code, a positive
// protocol major, and a version 1 or 2 this build understands. A relay
// payload carries its ws:// or wss:// URL and its rly_ ID; anything else
// fails before the caller touches the network.
func ParsePairLink(link string) (PairingPayload, error) {
	var payload PairingPayload
	parsed, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		return payload, fmt.Errorf("%w: %v", ErrPairLinkInvalid, err)
	}
	if parsed.Scheme != PairLinkScheme || parsed.Host != PairLinkHost {
		return payload, fmt.Errorf("%w: expected %s://%s", ErrPairLinkInvalid, PairLinkScheme, PairLinkHost)
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return payload, fmt.Errorf("%w: unexpected path %q", ErrPairLinkInvalid, parsed.Path)
	}
	if parsed.Fragment != "" || parsed.User != nil || parsed.Opaque != "" {
		return payload, ErrPairLinkInvalid
	}

	values := parsed.Query()
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) != 5 && len(keys) != 8 {
		return payload, fmt.Errorf("%w: expected 5 or 8 fields, found %d", ErrPairLinkInvalid, len(keys))
	}
	// A duplicate field survives Query() as a two-element slice; reject it.
	for _, key := range keys {
		if len(values[key]) != 1 {
			return payload, fmt.Errorf("%w: duplicate field %q", ErrPairLinkInvalid, key)
		}
	}

	version, err := strconv.Atoi(values.Get("version"))
	if err != nil || (version != 1 && version != PairLinkVersion) {
		return payload, fmt.Errorf("%w: unsupported payload version", ErrPairLinkInvalid)
	}
	payload.Version = version

	major, err := strconv.Atoi(values.Get("protocol"))
	if err != nil || major <= 0 {
		return payload, fmt.Errorf("%w: protocol major must be positive", ErrPairLinkInvalid)
	}
	payload.ProtocolMajor = major

	payload.Code = values.Get("code")
	if !pairingCodePattern.MatchString(payload.Code) {
		return payload, fmt.Errorf("%w: code is not a 32-byte base64url value", ErrPairLinkInvalid)
	}
	payload.Fingerprint = values.Get("fingerprint")
	if !ValidFingerprint(payload.Fingerprint) {
		return payload, fmt.Errorf("%w: fingerprint is not canonical", ErrPairLinkInvalid)
	}
	payload.Endpoint = values.Get("endpoint")
	if _, err := parsePairEndpoint(payload.Endpoint); err != nil {
		return payload, err
	}

	if _, relay := values["relay"]; !relay {
		if len(keys) != 5 {
			return payload, fmt.Errorf("%w: a direct payload carries five fields", ErrPairLinkInvalid)
		}
		return payload, nil
	}
	if version != PairLinkVersion {
		return payload, fmt.Errorf("%w: a version %d payload cannot carry the relay", ErrPairLinkInvalid, version)
	}
	if values.Get("relay") != "1" || len(keys) != 8 {
		return payload, fmt.Errorf("%w: the relay fields are malformed", ErrPairLinkInvalid)
	}
	payload.RelayID = values.Get("relayID")
	if !relayproto.ValidRelayID(payload.RelayID) {
		return payload, fmt.Errorf("%w: relay ID is not a rly_ identity", ErrPairLinkInvalid)
	}
	payload.RelayURL = values.Get("relayURL")
	if _, err := parseRelayEndpoint(payload.RelayURL); err != nil {
		return payload, err
	}
	return payload, nil
}

// parsePairEndpoint validates the endpoint field: HTTPS everywhere. The
// server always speaks TLS (pinned, TLS 1.3 minimum), so a plain-HTTP
// endpoint can only name a listener the pinned fingerprint cannot refer to —
// accepting one would pair a client to a connection its pin protects nothing
// on.
func parsePairEndpoint(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%w: invalid endpoint: %v", ErrPairLinkInvalid, err)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" {
		return "", fmt.Errorf("%w: endpoint must be a bare base URL", ErrPairLinkInvalid)
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", fmt.Errorf("%w: endpoint must not carry a path", ErrPairLinkInvalid)
	}
	if parsed.Hostname() == "" {
		return "", fmt.Errorf("%w: endpoint has no host", ErrPairLinkInvalid)
	}
	if parsed.Scheme != "https" {
		return "", fmt.Errorf("%w: endpoint scheme must be https", ErrPairLinkInvalid)
	}
	if parsed.Port() == "" {
		return "", fmt.Errorf("%w: endpoint has no port", ErrPairLinkInvalid)
	}
	return raw, nil
}

// parseRelayEndpoint validates the payload's relay URL: ws:// or wss://, a
// host, and no extras — the connection path a joining client dials.
func parseRelayEndpoint(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%w: invalid relay URL: %v", ErrPairLinkInvalid, err)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" {
		return "", fmt.Errorf("%w: relay URL must be a bare base URL", ErrPairLinkInvalid)
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", fmt.Errorf("%w: relay URL must not carry a path", ErrPairLinkInvalid)
	}
	if parsed.Hostname() == "" {
		return "", fmt.Errorf("%w: relay URL has no host", ErrPairLinkInvalid)
	}
	if parsed.Scheme != "ws" && parsed.Scheme != "wss" {
		return "", fmt.Errorf("%w: relay URL scheme must be ws or wss", ErrPairLinkInvalid)
	}
	return raw, nil
}
