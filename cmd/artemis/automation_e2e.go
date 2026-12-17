//go:build e2e

package main

// The Automation plugin lets an external test process list the running
// app's windows, read their native UI, send input and capture a frame over
// the socket MYGO_AUTOMATION names. Only e2e builds link it; release builds
// stay untouched.
import _ "github.com/egoist/mygo/plugins/automation"
