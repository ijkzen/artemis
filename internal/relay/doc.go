// Package relay implements the stateless Artemis relay.
//
// The relay forwards opaque TLS streams between clients and servers; it
// holds no database and never sees plaintext API content, device tokens, or
// PTY bytes.
//
// One Service carries three WebSocket paths: /v1/server is the server's JSON
// control connection (hello, authoritative grants, grant add/revoke acks),
// /v1/tunnel is the server's smux v2 data tunnel, and /v1/connect is one raw
// WebSocket per client TCP connection. Tickets are compared by SHA-256;
// grants live in memory only. The config file artemis-relay.jsonc carries
// the listener, public URL, TLS, enrolled server token hashes, limits,
// metrics listener, and log settings; --check validates it. /healthz and
// /readyz are unauthenticated and detail-free, the Prometheus exposition is
// served on its own listener, and every log record truncates the client IP
// outside debug level and never carries an authorization value, a ticket, or
// a payload.
//
// The wire types and constants live in protocol/relay.
package relay
