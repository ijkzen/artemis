package protocol

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// PairLinkVersion is the current version of the artemis://pair payload. A
// client refuses a payload whose version it does not understand.
const PairLinkVersion = 1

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
// certificate fingerprint to pin, and the protocol major to require. A client
// validates the payload before any network call.
type PairingPayload struct {
	// Version is the payload format version.
	Version int
	// Endpoint is the HTTPS base URL of the server, or plain HTTP only when
	// the host is loopback.
	Endpoint string
	// Code is the single-use pairing code.
	Code string
	// Fingerprint is the canonical sha256: certificate fingerprint to pin.
	Fingerprint string
	// ProtocolMajor is the wire protocol major the server must speak.
	ProtocolMajor int
}

// FormatPairLink renders the payload as its canonical artemis://pair URL. It
// fails on a payload a client would reject, so a server never advertises a
// link that cannot pair.
func FormatPairLink(payload PairingPayload) (string, error) {
	if payload.Version != PairLinkVersion {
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

	values := url.Values{}
	values.Set("version", strconv.Itoa(payload.Version))
	values.Set("endpoint", endpoint)
	values.Set("code", payload.Code)
	values.Set("fingerprint", payload.Fingerprint)
	values.Set("protocol", strconv.Itoa(payload.ProtocolMajor))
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
// fixed head, exactly the five documented fields in canonical form, an
// endpoint that is HTTPS anywhere or loopback HTTP, a canonical sha256:
// fingerprint, a 32-byte code, and a positive protocol major. Anything else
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
	if len(keys) != 5 {
		return payload, fmt.Errorf("%w: expected 5 fields, found %d", ErrPairLinkInvalid, len(keys))
	}
	// A duplicate field survives Query() as a two-element slice; reject it.
	for _, key := range keys {
		if len(values[key]) != 1 {
			return payload, fmt.Errorf("%w: duplicate field %q", ErrPairLinkInvalid, key)
		}
	}

	version, err := strconv.Atoi(values.Get("version"))
	if err != nil || version != PairLinkVersion {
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
	return payload, nil
}

// parsePairEndpoint validates the endpoint field: HTTPS anywhere, or plain
// HTTP only for loopback hosts — the server always speaks TLS, so a remote
// plain-HTTP endpoint can only be an attacker.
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
	host := parsed.Hostname()
	if host == "" {
		return "", fmt.Errorf("%w: endpoint has no host", ErrPairLinkInvalid)
	}
	switch parsed.Scheme {
	case "https":
		if parsed.Port() == "" {
			return "", fmt.Errorf("%w: endpoint has no port", ErrPairLinkInvalid)
		}
	case "http":
		if !isLoopbackHost(host) {
			return "", fmt.Errorf("%w: plain HTTP is allowed only on loopback", ErrPairLinkInvalid)
		}
	default:
		return "", fmt.Errorf("%w: endpoint scheme must be https", ErrPairLinkInvalid)
	}
	return raw, nil
}

// isLoopbackHost reports whether host addresses this machine. Literal IPv6
// zone identifiers are rejected: a scoped address is not a stable endpoint.
func isLoopbackHost(host string) bool {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
		if i := strings.Index(host, "%"); i >= 0 {
			return false
		}
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
