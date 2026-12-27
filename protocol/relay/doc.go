// Package relay holds the public relay protocol types.
//
// The relay protocol is hand-written and documented outside OpenAPI. It
// carries three WebSocket paths over TLS 1.3 with subprotocol
// artemis-relay.v1: /v1/server is the server's JSON control connection,
// /v1/tunnel is the server's smux v2 data tunnel, and /v1/connect is one raw
// WebSocket per client TCP connection. /v1/enroll is the only non-WebSocket
// /v1 route: a plain POST authenticated by an enrollment key that adds a
// dynamic server identity to the relay. Every /v1 request carries
// X-Artemis-Relay-Version with the major; a mismatch is refused with 426.
//
// The control messages are hello (authoritative grant set), hello_ok
// (heartbeat and binding smux settings), grant.add and grant.revoke (acked
// by grant.ack), and goaway. Tickets authorize transport only: the relay
// compares their SHA-256 and never sees a ticket value, an authorization
// header, or a payload byte.
package relay
