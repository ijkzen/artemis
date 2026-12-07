// Package serverrelay is the Artemis server's relay leg: the single outbound
// control connection and data tunnel a configured server keeps to its relay,
// with the reconnect schedule and grant re-sync the relay protocol needs.
//
// The leg dials the relay's /v1/server control WebSocket, sends the
// authoritative grant list in hello, opens the /v1/tunnel smux v2 session the
// relay opens streams on, and pipes every accepted stream to the server's own
// TLS listener, so the inner connection stays end-to-end TLS to the pinned
// certificate. Control or tunnel death reconnects on a 1-second exponential
// schedule (×2, 30-second cap, jitter) and re-sends hello from the grant
// source, which is how a relay restart re-registers the grants.
package serverrelay
