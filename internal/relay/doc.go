// Package relay implements the stateless Artemis relay.
//
// The relay forwards opaque TLS streams between clients and servers; it holds
// no database and never sees plaintext API content, device tokens, or PTY
// bytes.
package relay
