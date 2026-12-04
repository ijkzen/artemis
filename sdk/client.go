package sdk

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/version"
	"github.com/ijkzen/artemis/protocol"
)

// maxMetaBytes bounds the /meta response.
const maxMetaBytes = 1 << 20

// TokenSource supplies the bearer token for each request. Tokens are never
// stored by the SDK beyond the request and are never logged.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// TokenSourceFunc adapts a function to TokenSource.
type TokenSourceFunc func(ctx context.Context) (string, error)

// Token implements TokenSource.
func (f TokenSourceFunc) Token(ctx context.Context) (string, error) {
	return f(ctx)
}

// StaticToken returns a TokenSource that always yields token.
func StaticToken(token string) TokenSource {
	return TokenSourceFunc(func(context.Context) (string, error) {
		return token, nil
	})
}

// Config configures one server connection.
type Config struct {
	// Endpoint is the direct HTTPS base URL. It is ignored as a network
	// address when Transport is set, but is still used to build request URLs.
	Endpoint string
	// Token is required. The SDK never persists it.
	Token TokenSource
	// Pin is the SHA-256 digest of the server certificate. It is required for
	// the built-in pinned-TLS transport. There is no insecure-TLS option.
	Pin [32]byte
	// Transport overrides the built-in pinned-TLS transport for relay and
	// in-process connections. It must already present a trusted channel.
	Transport http.RoundTripper
	// UserAgent is sent with every request when non-empty.
	UserAgent string
	// RequiredCapabilities must all be advertised by the server in /meta.
	RequiredCapabilities []string
}

// Client owns one server connection. Construction validates config; Connect
// performs the /meta handshake before any authenticated call is allowed.
type Client struct {
	cfg     Config
	direct  bool
	baseURL string
	http    *http.Client

	mu        sync.Mutex
	connected bool
	closed    bool
	meta      protocol.Meta
	api       *protocol.Client
}

// NewClient validates cfg and returns an unconnected client.
func NewClient(cfg Config) (*Client, error) {
	if cfg.Token == nil {
		return nil, fmt.Errorf("sdk: Config.Token is required")
	}
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")

	var base http.RoundTripper
	direct := cfg.Transport == nil
	if direct {
		if endpoint == "" {
			return nil, fmt.Errorf("sdk: Config.Endpoint is required without a transport")
		}
		u, err := url.Parse(endpoint)
		if err != nil {
			return nil, fmt.Errorf("sdk: invalid endpoint: %w", err)
		}
		if u.Scheme != "https" {
			return nil, fmt.Errorf("sdk: endpoint scheme must be https; there is no insecure-TLS option")
		}
		if u.Host == "" {
			return nil, fmt.Errorf("sdk: endpoint has no host")
		}
		if u.User != nil {
			return nil, fmt.Errorf("sdk: endpoint must not carry userinfo")
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("sdk: endpoint must not carry a query or fragment")
		}
		if cfg.Pin == ([32]byte{}) {
			return nil, fmt.Errorf("sdk: Config.Pin is required for a direct connection")
		}
		base = clientkit.PinnedHTTPClient(cfg.Pin).Transport
	} else {
		if endpoint == "" {
			endpoint = "http://artemis.in-process"
		}
		if _, err := url.Parse(endpoint); err != nil {
			return nil, fmt.Errorf("sdk: invalid endpoint: %w", err)
		}
		base = cfg.Transport
	}

	client := &http.Client{
		Transport: &authTransport{
			base:      base,
			tokens:    cfg.Token,
			userAgent: cfg.UserAgent,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &Client{
		cfg:     cfg,
		direct:  direct,
		baseURL: endpoint,
		http:    client,
	}, nil
}

// Connect performs the GET /meta handshake, rejects a pin mismatch, a
// protocol-major mismatch, a client below the server minimum, and missing
// required capabilities. It is idempotent.
func (c *Client) Connect(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrClosed
	}
	if c.connected {
		return nil
	}

	meta, err := c.fetchMeta(ctx)
	if err != nil {
		var pinErr *clientkit.PinMismatchError
		if errors.As(err, &pinErr) {
			return &PinMismatchError{Expected: pinErr.Expected, Actual: pinErr.Actual}
		}
		return err
	}
	if err := c.validateMeta(meta); err != nil {
		return err
	}
	api, err := protocol.NewClient(c.baseURL, protocol.WithClient(c.http))
	if err != nil {
		return fmt.Errorf("sdk: build API client: %w", err)
	}
	c.meta = *meta
	c.connected = true
	c.api = api
	return nil
}

// Close releases idle connections. It is idempotent.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	c.connected = false
	c.http.CloseIdleConnections()
	return nil
}

// Meta returns the metadata read during Connect. It is empty before Connect.
func (c *Client) Meta() protocol.Meta {
	c.mu.Lock()
	defer c.mu.Unlock()
	meta := c.meta
	meta.Capabilities = append([]string(nil), c.meta.Capabilities...)
	return meta
}

// API returns the low-level generated client for operations the curated
// facade does not cover. It is nil before a successful Connect. The generated
// types carry no stability promise.
func (c *Client) API() *protocol.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.connected {
		return nil
	}
	return c.api
}

func (c *Client) fetchMeta(ctx context.Context) (*protocol.Meta, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/meta", nil)
	if err != nil {
		return nil, fmt.Errorf("sdk: build handshake request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sdk: handshake with %s: %w", c.baseURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		apiErr := apiErrorFromResponse(resp)
		if resp.StatusCode == http.StatusUpgradeRequired {
			return nil, &IncompatibleError{
				ClientProtocol: protocol.ProtocolVersion,
				Reason:         apiErr.Message,
			}
		}
		return nil, apiErr
	}

	var meta protocol.Meta
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMetaBytes)).Decode(&meta); err != nil {
		return nil, fmt.Errorf("sdk: decode server metadata: %w", err)
	}
	return &meta, nil
}

func (c *Client) validateMeta(meta *protocol.Meta) error {
	reported, err := protocol.ParseFingerprint(meta.Fingerprint)
	if err != nil {
		return &IncompatibleError{
			ServerProtocol: meta.ProtocolVersion,
			Reason:         "server reported an invalid certificate fingerprint",
		}
	}
	if c.direct && subtle.ConstantTimeCompare(reported[:], c.cfg.Pin[:]) != 1 {
		return &PinMismatchError{
			Expected: protocol.FormatFingerprint(c.cfg.Pin),
			Actual:   meta.Fingerprint,
		}
	}

	serverMajor, ok := majorVersion(meta.ProtocolVersion)
	clientMajor, clientOK := majorVersion(protocol.ProtocolVersion)
	if !ok || !clientOK || serverMajor != clientMajor {
		return &IncompatibleError{
			ServerProtocol:   meta.ProtocolVersion,
			ClientProtocol:   protocol.ProtocolVersion,
			MinClientVersion: meta.MinClientVersion,
			Reason:           fmt.Sprintf("server speaks protocol %s, client speaks %s", meta.ProtocolVersion, protocol.ProtocolVersion),
		}
	}

	if !versionAtLeast(version.Version, meta.MinClientVersion) {
		return &IncompatibleError{
			ServerProtocol:   meta.ProtocolVersion,
			ClientProtocol:   protocol.ProtocolVersion,
			MinClientVersion: meta.MinClientVersion,
			Reason:           fmt.Sprintf("server requires client version %s or newer (this client is %s)", meta.MinClientVersion, version.Version),
		}
	}

	if missing := missingCapabilities(c.cfg.RequiredCapabilities, meta.Capabilities); len(missing) > 0 {
		return &MissingCapabilityError{
			Missing:    missing,
			Advertised: append([]string(nil), meta.Capabilities...),
		}
	}
	return nil
}

func missingCapabilities(required, advertised []string) []string {
	if len(required) == 0 {
		return nil
	}
	have := make(map[string]struct{}, len(advertised))
	for _, capability := range advertised {
		have[capability] = struct{}{}
	}
	var missing []string
	for _, capability := range required {
		if _, ok := have[capability]; !ok {
			missing = append(missing, capability)
		}
	}
	return missing
}

func majorVersion(v string) (int, bool) {
	major, _, _ := strings.Cut(v, ".")
	n, err := strconv.Atoi(major)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// versionAtLeast reports whether version >= minimum for dotted numeric
// versions. Pre-release and build suffixes are ignored. Malformed input fails
// closed.
func versionAtLeast(candidate, minimum string) bool {
	c, ok := parseVersion(candidate)
	if !ok {
		return false
	}
	m, ok := parseVersion(minimum)
	if !ok {
		return false
	}
	for i := range c {
		if c[i] != m[i] {
			return c[i] > m[i]
		}
	}
	return true
}

func parseVersion(v string) ([3]int, bool) {
	var parts [3]int
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	if v == "" {
		return parts, false
	}
	fields := strings.Split(v, ".")
	if len(fields) > len(parts) {
		return parts, false
	}
	for i, field := range fields {
		n, err := strconv.Atoi(field)
		if err != nil || n < 0 {
			return parts, false
		}
		parts[i] = n
	}
	return parts, true
}

func apiErrorFromResponse(resp *http.Response) *APIError {
	apiErr := &APIError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	if value := resp.Header.Get("Retry-After"); value != "" {
		if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 {
			apiErr.RetryAfter = time.Duration(seconds) * time.Second
		}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	if err != nil || len(data) == 0 {
		return apiErr
	}
	var envelope struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return apiErr
	}
	if envelope.Error.Type != "" {
		apiErr.Type = envelope.Error.Type
	}
	if envelope.Error.Code != "" {
		apiErr.Code = envelope.Error.Code
	}
	if envelope.Error.Message != "" {
		apiErr.Message = envelope.Error.Message
	}
	return apiErr
}

// authTransport adds the bearer token and user agent to every request. A token
// source failure fails the request; the SDK never retries without a token.
type authTransport struct {
	base      http.RoundTripper
	tokens    TokenSource
	userAgent string
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if clone.Header.Get("Authorization") == "" {
		token, err := t.tokens.Token(req.Context())
		if err != nil {
			return nil, fmt.Errorf("sdk: obtain token: %w", err)
		}
		if token == "" {
			return nil, fmt.Errorf("sdk: token source returned an empty token")
		}
		clone.Header.Set("Authorization", "Bearer "+token)
	}
	if t.userAgent != "" && clone.Header.Get("User-Agent") == "" {
		clone.Header.Set("User-Agent", t.userAgent)
	}
	return t.base.RoundTrip(clone)
}

// CloseIdleConnections lets http.Client.CloseIdleConnections reach the
// transport underneath the auth wrapper.
func (t *authTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
