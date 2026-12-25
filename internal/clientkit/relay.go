package clientkit

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// DefaultRelayHandshake bounds one relay connect attempt: ten seconds, the
// relay's own stream-open timeout.
const DefaultRelayHandshake = 10 * time.Second

// maxRelayClientMessage is the relay's client-message cap: one binary
// WebSocket message is one byte chunk, so the read limit matches the relay's.
const maxRelayClientMessage = 1 << 20

// RelayError is a refused relay connect: the relay's Error envelope with the
// refusal's HTTP status, its code, and how long the relay asked to be left
// alone. The connection state machine branches on it: 401 and 403 are
// terminal (relay_denied), 426 is terminal (incompatible), and 404, 429,
// 503, and the network family retry on the schedule, honoring Retry-After.
type RelayError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
}

func (e *RelayError) Error() string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("clientkit: relay refused the connection: %d %s (%s); retry after %s",
			e.Status, e.Code, e.Message, e.RetryAfter)
	}
	return fmt.Sprintf("clientkit: relay refused the connection: %d %s (%s)", e.Status, e.Code, e.Message)
}

// RelayTransportConfig configures the client's transport through one relay.
type RelayTransportConfig struct {
	// URL is the relay's public base URL: ws:// or wss://. The outer
	// connection verifies the relay's TLS normally; the relay is never
	// pinned, because the inner server pin is the integrity boundary.
	URL string
	// RelayID names the server at the relay.
	RelayID string
	// Tickets supplies the relay ticket for every new connection. A missing
	// ticket fails the dial without a connection.
	Tickets TokenSource
	// Pin is the SHA-256 digest of the server's certificate. Required: the
	// inner TLS 1.3 runs pinned, with no SNI and no hostname check.
	Pin [32]byte
	// HandshakeTimeout bounds one relay connect. Zero uses ten seconds.
	HandshakeTimeout time.Duration
}

// RelayTransport carries HTTP to a server through its relay. One raw
// /v1/connect WebSocket per inner TLS connection, exactly as the protocol
// documents: the transport dials on every connection http.Transport opens,
// presents the relay ticket, and wraps the WebSocket in TLS 1.3 pinned to
// the server's certificate. The relay sees only ciphertext.
type RelayTransport struct {
	cfg       RelayTransportConfig
	handshake time.Duration
	inner     *http.Transport
}

// NewRelayTransport validates cfg and returns the transport.
func NewRelayTransport(cfg RelayTransportConfig) (*RelayTransport, error) {
	if cfg.URL == "" {
		return nil, errors.New("clientkit: RelayTransportConfig.URL is required")
	}
	if cfg.RelayID == "" {
		return nil, errors.New("clientkit: RelayTransportConfig.RelayID is required")
	}
	if cfg.Tickets == nil {
		return nil, errors.New("clientkit: RelayTransportConfig.Tickets is required")
	}
	if cfg.Pin == ([32]byte{}) {
		return nil, errors.New("clientkit: RelayTransportConfig.Pin is required: the inner TLS has no other verification")
	}
	handshake := cfg.HandshakeTimeout
	if handshake <= 0 {
		handshake = DefaultRelayHandshake
	}
	transport := &RelayTransport{cfg: cfg, handshake: handshake}
	transport.inner = &http.Transport{
		DialTLSContext:    transport.dialInner,
		ForceAttemptHTTP2: false,
		// Inner HTTP/1.1 gives every long-lived feed its own connection. Keep
		// idle connections warm for parallel request bursts instead of the
		// Go default of 2 idle conns per host, which closes extras and forces
		// a fresh /v1/connect dial (and rate-limit token) on the next request.
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
	}
	return transport, nil
}

// RoundTrip sends req through the relay.
func (t *RelayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.inner.RoundTrip(req)
}

// CloseIdleConnections drops pooled relay connections.
func (t *RelayTransport) CloseIdleConnections() {
	t.inner.CloseIdleConnections()
}

// dialInner opens one relay connection and layers the pinned inner TLS over
// it. It is http.Transport's DialTLSContext: http.Transport runs the
// handshake on the returned connection, which is where the pin check
// happens. No SNI, no hostname verification — the pin is the whole identity
// check.
func (t *RelayTransport) dialInner(ctx context.Context, _, _ string) (net.Conn, error) {
	ticket, err := t.cfg.Tickets.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("clientkit: obtain relay ticket: %w", err)
	}
	if strings.TrimSpace(ticket) == "" {
		return nil, errors.New("clientkit: the relay ticket source returned an empty ticket")
	}

	dialCtx, cancel := context.WithTimeout(ctx, t.handshake)
	defer cancel()
	header := http.Header{}
	header.Set("Authorization", "Bearer "+ticket)
	header.Set(relayproto.HeaderRelayID, t.cfg.RelayID)
	header.Set(relayproto.HeaderVersion, "1")
	ws, resp, err := websocket.Dial(dialCtx, trimBase(t.cfg.URL)+relayproto.PathConnect, &websocket.DialOptions{
		HTTPHeader:      header,
		Subprotocols:    []string{relayproto.Subprotocol},
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		if resp == nil {
			// A network failure: the state machine retries on its schedule.
			return nil, err
		}
		return nil, refusedRelayError(resp)
	}
	ws.SetReadLimit(maxRelayClientMessage)
	nc := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	return tls.Client(nc, PinnedTLSConfig(t.cfg.Pin)), nil
}

// refusedRelayError parses a refused dial's Error envelope.
func refusedRelayError(resp *http.Response) error {
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if readErr != nil {
		return fmt.Errorf("clientkit: relay refused the connection with status %d: %w", resp.StatusCode, readErr)
	}
	envelope, err := relayproto.DecodeError(body)
	if err != nil {
		return fmt.Errorf("clientkit: relay refused the connection with status %d: unreadable body", resp.StatusCode)
	}
	return &RelayError{
		Status:     resp.StatusCode,
		Code:       envelope.Code,
		Message:    envelope.Message,
		RetryAfter: retryAfter(resp.Header.Get("Retry-After")),
	}
}

// retryAfter parses the Retry-After header's seconds form.
func retryAfter(raw string) time.Duration {
	if raw == "" {
		return 0
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || seconds < 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

// trimBase removes one trailing slash from a base URL.
func trimBase(raw string) string {
	return strings.TrimSuffix(raw, "/")
}

// RelayBase converts a relay's ws:// or wss:// URL into the https base a
// request URL builds on: the transport ignores the host, and a well-formed
// base keeps every request path intact.
func RelayBase(relayURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(relayURL))
	if err != nil || parsed.Hostname() == "" ||
		(parsed.Scheme != "ws" && parsed.Scheme != "wss") {
		return "", fmt.Errorf("clientkit: %q is not a ws:// or wss:// relay URL", relayURL)
	}
	return "https://" + parsed.Host, nil
}
