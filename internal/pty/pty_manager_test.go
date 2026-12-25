//go:build unix

package pty_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/pty"
)

// The manager-level contract on top of the socket tests: a clean exit
// carries its code, a killed group carries its signal, Delete is
// idempotent around an exit, and a resize reaches the child's termios.

// TestPTYManagerCarriesTheExitCode pins the exit fact: a child that exits
// 7 leaves the snapshot's ExitCode at 7 with no signal.
func TestPTYManagerCarriesTheExitCode(t *testing.T) {
	t.Parallel()
	manager := pty.New(pty.Options{})
	t.Cleanup(func() { shutdown(t, manager) })
	snapshot := startPTY(t, manager, "exit 7")
	exited := waitStatus(t, manager, snapshot.ID, pty.StatusExited)
	if exited.ExitCode == nil || *exited.ExitCode != 7 {
		t.Fatalf("exit code = %v, want 7", exited.ExitCode)
	}
	if exited.Signal != "" {
		t.Fatalf("a clean exit carried the signal %q", exited.Signal)
	}
}

// TestPTYManagerReportsTheKillSignal pins the signal mapping: a child that
// dies by a signal (here by its own `kill -9`, the mapping's real input)
// leaves the snapshot with the signal name and no exit code. The kill
// sequence itself is the procgroup package's contract.
func TestPTYManagerReportsTheKillSignal(t *testing.T) {
	t.Parallel()
	manager := pty.New(pty.Options{})
	t.Cleanup(func() { shutdown(t, manager) })
	snapshot := startPTY(t, manager, "kill -9 $$")
	exited := waitStatus(t, manager, snapshot.ID, pty.StatusExited)
	if exited.ExitCode != nil {
		t.Fatalf("a signal death carries the exit code %v, want nil", *exited.ExitCode)
	}
	if exited.Signal != "SIGKILL" {
		t.Fatalf("the signal name is %q, want SIGKILL", exited.Signal)
	}
}

// TestPTYManagerDeleteAroundAnExit pins Delete's idempotence: it removes a
// live PTY, an exited PTY it removes too, and a second call is ErrNotFound
// rather than a panic.
func TestPTYManagerDeleteAroundAnExit(t *testing.T) {
	t.Parallel()
	manager := pty.New(pty.Options{})
	t.Cleanup(func() { shutdown(t, manager) })
	snapshot := startPTY(t, manager, "exit 0")
	waitStatus(t, manager, snapshot.ID, pty.StatusExited)
	if err := manager.Delete("ws_1", snapshot.ID); err != nil {
		t.Fatalf("Delete of an exited PTY: %v", err)
	}
	if err := manager.Delete("ws_1", snapshot.ID); err == nil {
		t.Fatal("a second Delete must be an error, not a silent success")
	}
}

// TestPTYManagerResizeReachesTheChild pins the winsize path: after a
// Resize, the child's stty reports the new geometry, not the spawn's 24×80.
func TestPTYManagerResizeReachesTheChild(t *testing.T) {
	t.Parallel()
	manager := pty.New(pty.Options{})
	t.Cleanup(func() { shutdown(t, manager) })
	// The child reads one line, then prints "rows cols" from its own tty.
	snapshot := startPTY(t, manager, "read line; stty size")
	if err := manager.Resize("ws_1", snapshot.ID, 120, 40); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	if err := manager.Write(snapshot.ID, []byte("go\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	attach, err := manager.Ticket("ws_1", snapshot.ID)
	if err != nil {
		t.Fatalf("Ticket: %v", err)
	}
	server := httptest.NewServer(manager.AttachHandler())
	defer server.Close()
	client, response := dialWS(t, server, attach.WSPath)
	if client == nil {
		t.Fatalf("handshake = %d, want 101", response.StatusCode)
	}
	defer client.close()
	// The child may exit before the socket attaches: its output then arrives
	// in the replay ring before the cursor frame, not in later live frames.
	var seen strings.Builder
	seen.WriteString(client.readReplay(t))
	client.readUntilText(t, &seen, "40 120")
}
