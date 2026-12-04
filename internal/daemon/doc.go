// Package daemon is the server composition root and HTTP API.
//
// It owns the state directory lock, the SQLite database, the blob store, the
// local token, the TLS identity, the optional listener, and the discovery file.
// cmd/artemisd and sdk/server both start this same code path. Later tickets add
// workspaces, sessions, the agent runtime, and the event log here.
package daemon
