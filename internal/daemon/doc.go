// Package daemon is the server composition root and HTTP API.
//
// It owns the state directory lock, the SQLite database, the blob store, the
// local token, the TLS identity, the optional listener, and the discovery file.
// cmd/artemisd and sdk/server both start this same code path. The HTTP handlers
// serve workspaces and sessions from the event log in internal/state and stream
// committed events over SSE. Later tickets add the agent runtime here.
package daemon
