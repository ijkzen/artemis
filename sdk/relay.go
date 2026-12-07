package sdk

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
)

// RelayTransportConfig configures the SDK's transport through a self-hosted
// relay: the relay's public URL, the relay ID naming the server there, the
// relay ticket source, and the server certificate pin the inner TLS
// verifies.
type RelayTransportConfig struct {
	// URL is the relay's public base URL: ws:// or wss://. The outer
	// connection verifies the relay's TLS normally; the relay is never
	// pinned, because the inner server pin is the integrity boundary.
	URL string
	// RelayID names the server at the relay.
	RelayID string
	// Ticket supplies the relay ticket for every new connection. Tokens are
	// never stored by the SDK beyond the connection.
	Ticket TokenSource
	// Pin is the SHA-256 digest of the server's certificate. Required: the
	// inner TLS 1.3 runs pinned, with no SNI and no hostname check.
	Pin [32]byte
	// HandshakeTimeout bounds one relay connect. Zero uses ten seconds.
	HandshakeTimeout time.Duration
}

// RelayTransport carries HTTP to a server through its relay. One raw
// /v1/connect WebSocket per inner TLS connection; the transport presents the
// relay ticket at the relay and runs the inner TLS 1.3 pinned to the
// server's certificate, so the relay sees only ciphertext. API access still
// authenticates with the device token on top.
type RelayTransport struct {
	inner *clientkit.RelayTransport
}

// NewRelayTransport validates cfg and returns the transport.
func NewRelayTransport(cfg RelayTransportConfig) (*RelayTransport, error) {
	inner, err := clientkit.NewRelayTransport(clientkit.RelayTransportConfig{
		URL:              cfg.URL,
		RelayID:          cfg.RelayID,
		Tickets:          cfg.Ticket,
		Pin:              cfg.Pin,
		HandshakeTimeout: cfg.HandshakeTimeout,
	})
	if err != nil {
		return nil, err
	}
	return &RelayTransport{inner: inner}, nil
}

// RoundTrip implements http.RoundTripper.
func (t *RelayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.inner.RoundTrip(req)
}

// CloseIdleConnections drops pooled relay connections.
func (t *RelayTransport) CloseIdleConnections() {
	t.inner.CloseIdleConnections()
}

// RelayBase converts a relay's ws:// or wss:// URL into the https base a
// Client builds request URLs on: the transport ignores the host, and a
// well-formed base keeps every request path intact.
func RelayBase(relayURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(relayURL))
	if err != nil || parsed.Hostname() == "" ||
		(parsed.Scheme != "ws" && parsed.Scheme != "wss") {
		return "", fmt.Errorf("sdk: %q is not a ws:// or wss:// relay URL", relayURL)
	}
	return "https://" + parsed.Host, nil
}
