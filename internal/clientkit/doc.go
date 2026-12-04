// Package clientkit holds the platform-independent client transport,
// handshake, reconnect state machine, SSE fan-out, and session sync.
//
// It depends on protocol only. It must not import MyGo or any UI package.
package clientkit
