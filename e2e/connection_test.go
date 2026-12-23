//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// TestManagedServerConnectsAndReports protects the zero-setup connection
// path: with the daemon beside the client, the shell attaches its managed
// child, names it in the server switcher, and the switcher menu reports
// the live connection state in the server row's description.
func TestManagedServerConnectsAndReports(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{})
	f.waitConnected(30 * time.Second)

	tree := f.client.tree(f.winID)
	if tree.byLabelPrefix("Server Local server") == nil {
		t.Errorf("the server switcher does not name the managed server\n%s", tree.summarize(150))
	}

	// The switcher menu lists the server with its live state.
	f.press("server-switcher")
	f.waitTree(5*time.Second, "the switcher menu to show the live state", func(s *treeSnapshot) bool {
		row := s.byRole("menuItemRadio", "Local server")
		return row != nil && row.Description == "Connected"
	})
	if added := f.client.tree(f.winID).byLabel("Add server"); added == nil {
		t.Error("the switcher menu has no Add server entry")
	}
	f.pressEscape()
}

// TestNoManagedChildStartsDisconnected protects the cold-start path: with
// no daemon beside the client, the shell boots disconnected, and Settings
// is reachable from that state.
func TestNoManagedChildStartsDisconnected(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{withoutDaemon: true})
	f.waitTree(15*time.Second, "the disconnected footer", func(s *treeSnapshot) bool {
		return s.byLabel("No server attached") != nil
	})

	f.press("sidebar-settings")
	f.waitTree(5*time.Second, "the settings navigation", func(s *treeSnapshot) bool {
		return s.byRole("tab", "Servers") != nil
	})
}

// TestSecondInstanceExitsQuickly protects the single-instance lock: a
// second launch that shares the first's runtime identity hands its command
// line over and exits without opening a second window or daemon.
func TestSecondInstanceExitsQuickly(t *testing.T) {
	t.Parallel()

	first := startApp(t, startOptions{})
	first.waitConnected(30 * time.Second)
	pidBefore, err := readDaemonPID(first.stateDir)
	if err != nil {
		t.Fatalf("read daemon pid before second launch: %v", err)
	}

	// The second launch shares the home and runtime dir but gets its own
	// automation socket, so it can be observed while it exits.
	socket := filepath.Join(first.dir, "second.sock")
	cmd := exec.Command(first.bin)
	cmd.Dir = first.dir
	cmd.Env = append(first.env(), "MYGO_AUTOMATION="+socket)
	output := &lockedBuffer{}
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the second instance: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the second instance exited %v\n%s", err, output.String())
		}
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("the second instance did not exit within 20s\n%s", output.String())
	}

	// The first instance still answers, and grew no second window.
	windows := first.client.windows()
	if len(windows) != 1 {
		t.Errorf("after the second launch %d windows are open, want 1", len(windows))
	}
	if pidAfter, err := readDaemonPID(first.stateDir); err != nil || pidAfter != pidBefore {
		t.Errorf("daemon PID after second launch = %d (%v), want unchanged %d", pidAfter, err, pidBefore)
	}
}

// TestDaemonCrashShowsDisconnected protects the managed supervision: when
// the managed daemon dies, the switcher menu reports the broken state in
// the server row's description, and the supervisor brings a fresh child
// up — a new pid in the discovery file — and reconnects.
func TestDaemonCrashShowsDisconnected(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{})
	f.waitConnected(30 * time.Second)

	// Kill the managed child by the pid its discovery file names.
	before, err := readDaemonPID(f.stateDir)
	if err != nil {
		t.Fatalf("read the daemon pid: %v", err)
	}
	if out, err := killPID(before); err != nil {
		t.Fatalf("kill the daemon: %v\n%s", err, out)
	}

	// The menu's server row leaves the live state.
	f.press("server-switcher")
	f.waitTree(30*time.Second, "the server row to leave the live state", func(s *treeSnapshot) bool {
		row := s.byRole("menuItemRadio", "Local server")
		return row != nil && row.Description != "Connected"
	})
	f.pressEscape()

	// The supervisor replaces the child: a new pid in the discovery file,
	// and the row reports live again once the menu is open.
	deadline := time.Now().Add(60 * time.Second)
	for {
		after, err := readDaemonPID(f.stateDir)
		if err == nil && after != before && after > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the managed daemon was not replaced within 60s (pid %d)", before)
		}
		time.Sleep(300 * time.Millisecond)
	}
	f.press("server-switcher")
	f.waitTree(30*time.Second, "the replacement daemon to connect", func(s *treeSnapshot) bool {
		row := s.byRole("menuItemRadio", "Local server")
		return row != nil && row.Description == "Connected"
	})
	f.pressEscape()
}

func readDaemonPID(stateDir string) (int, error) {
	raw, err := os.ReadFile(filepath.Join(stateDir, "server.json"))
	if err != nil {
		return 0, err
	}
	var file struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return 0, err
	}
	if file.PID == 0 {
		return 0, errNoPID
	}
	return file.PID, nil
}

var errNoPID = fmt.Errorf("server.json names no pid")

func killPID(pid int) (string, error) {
	cmd := exec.Command("kill", "-TERM", strconv.Itoa(pid))
	out, err := cmd.CombinedOutput()
	return string(out), err
}
