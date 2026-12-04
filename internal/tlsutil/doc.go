// Package tlsutil owns the server's self-signed TLS identity.
//
// The certificate is ECDSA P-256 and persists in the state directory so its
// SHA-256 fingerprint is stable across restarts. Clients pin that fingerprint;
// rotation is a re-pairing event, never silent.
package tlsutil
