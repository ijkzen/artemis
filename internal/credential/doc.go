// Package credential stores provider and MCP credentials in the state
// database.
//
// The values are plaintext by decision (ADR-0013): the database file is 0600
// inside the 0700 state directory, and the server keeps them out of events,
// exports, notifications, logs, model context, and child environments. The
// write-only API never returns a value; the store has no keychain, age file,
// or passphrase, and no other backend.
package credential
