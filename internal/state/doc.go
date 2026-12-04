// Package state owns the server state directory.
//
// The state directory holds the SQLite database, the content-addressed blob
// store, the single-instance lock, and later tool output, snapshots,
// worktrees, and backups. Every file is private to the server's OS user:
// directories are 0700 and files are 0600.
package state
