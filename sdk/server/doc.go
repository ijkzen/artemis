// Package server is the public in-process embed facade.
//
// It starts the same daemon composition root the standalone artemisd binary
// uses, optionally with a loopback listener, and shuts down idempotently. See
// ADR-0008.
package server
