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
// relay payload minted them, and version 2 links pair without the server
// name version 3 carries.
const PairLinkVersion = 3

// PairLinkScheme and PairLinkHost form the fixed head of the payload:
// "artemis://pair?…".
const (
	PairLinkScheme = "artemis"
	PairLinkHost   = "pair"
	// maxPairLinkServerName bounds the server name a payload carries, the
	// device name's own bound.
	maxPairLinkServerName = 64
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
	// ServerName is the server's own display name — its hostname — present
	// only on a version 3 payload. The claiming client names its saved
	// server entry after it, so the entry reads the server it reaches
	// instead of the device that claimed.
	ServerName string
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
	// A version 3 payload always names its server; older payloads carry no
	// name at all.
	if payload.Version == PairLinkVersion && strings.TrimSpace(payload.ServerName) == "" {
		return "", fmt.Errorf("protocol: a version %d payload names its server", PairLinkVersion)
	}
	if payload.ServerName != "" && payload.Version != PairLinkVersion {
		return "", fmt.Errorf("protocol: pair-link version %d cannot carry the server name", payload.Version)
	}
	serverName := strings.TrimSpace(payload.ServerName)
	if len(serverName) > maxPairLinkServerName {
		serverName = serverName[:maxPairLinkServerName]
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
	if payload.Version == PairLinkVersion {
		values.Set("serverName", serverName)
	}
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
// fixed head, exactly the documented fields in canonical form — six for a
// version 3 direct pairing, five for the older ones, nine for a version 3
// relay pairing, eight for the older ones — an HTTPS-only endpoint with an
// explicit port, a canonical sha256: fingerprint, a 32-byte code, a positive
// protocol major, and a version this build understands. A version 3 payload
// names its server; a relay payload carries its ws:// or wss:// URL and its
// rly_ ID. Anything else fails before the caller touches the network.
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
	// A version 3 payload names its server, one field more than the older
	// payloads: a version 1 pairs direct over five fields, a version 2
	// carries five direct or eight relay fields, and a version 3 carries
	// six direct or nine relay ones.
	switch {
	case len(keys) == 5 || len(keys) == 6 || len(keys) == 8 || len(keys) == 9:
	default:
		return payload, fmt.Errorf("%w: expected 5, 6, 8, or 9 fields, found %d", ErrPairLinkInvalid, len(keys))
	}
	// A duplicate field survives Query() as a two-element slice; reject it.
	for _, key := range keys {
		if len(values[key]) != 1 {
			return payload, fmt.Errorf("%w: duplicate field %q", ErrPairLinkInvalid, key)
		}
	}

	version, err := strconv.Atoi(values.Get("version"))
	if err != nil || (version != 1 && version != 2 && version != PairLinkVersion) {
		return payload, fmt.Errorf("%w: unsupported payload version", ErrPairLinkInvalid)
	}
	switch {
	case version == 1 && len(keys) != 5,
		version == 2 && len(keys) != 5 && len(keys) != 8,
		version == PairLinkVersion && len(keys) != 6 && len(keys) != 9:
		return payload, fmt.Errorf("%w: version %d carries the wrong field count", ErrPairLinkInvalid, version)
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
	if version == PairLinkVersion {
		payload.ServerName = strings.TrimSpace(values.Get("serverName"))
		if len(payload.ServerName) > maxPairLinkServerName || payload.ServerName == "" {
			return payload, fmt.Errorf("%w: the server name is empty or too long", ErrPairLinkInvalid)
		}
	}

	if _, relay := values["relay"]; !relay {
		if len(keys) != 5 && len(keys) != 6 {
			return payload, fmt.Errorf("%w: a direct payload carries five or six fields", ErrPairLinkInvalid)
		}
		return payload, nil
	}
	if version == 1 {
		return payload, fmt.Errorf("%w: a version 1 payload cannot carry the relay", ErrPairLinkInvalid)
	}
	relayKeys := 8
	if version == PairLinkVersion {
		relayKeys = 9
	}
	if values.Get("relay") != "1" || len(keys) != relayKeys {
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
