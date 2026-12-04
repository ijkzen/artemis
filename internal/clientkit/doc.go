// Package clientkit holds the shared client-side transport, handshake,
// reconnect state machine, SSE fan-out, and session sync machinery.
//
// It knows nothing about the desktop or mobile applications; registry, token
// persistence, and UI state live above it. The pinned-TLS direct transport and
// the in-memory handler transport live here so the SDK and the clients share
// one implementation.
package clientkit
