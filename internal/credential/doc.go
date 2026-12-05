// Package credential stores provider and MCP credentials outside the database.
//
// The default store is the operating system's keychain; when it is unavailable
// a passphrase-encrypted age file is used instead. The passphrase comes from an
// environment variable or a 0600 file, never from the command line. Nothing in
// this package logs a credential value or a passphrase, and the file store has
// no plaintext mode.
package credential
