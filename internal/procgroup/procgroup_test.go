//go:build unix

package procgroup_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/procgroup"
)

// The process-group contract: every child gets a group of its own, a
// cancellation reaches the grandchildren that inherited it — even after the
// parent already exited and orphaned the group — SIGTERM escalates to
// SIGKILL after the grace, a finished or absent child is left alone, and
// ExitStatus maps each wait outcome to its code or signal.

// awaitGone waits until the pid no longer exists, bounded.
func awaitGone(t *testing.T, pid int, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s (pid %d) survived the kill", what, pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// pidOf reads a pid file the script wrote, waiting for it to appear.
func pidOf(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			var pid int
			if _, err := fmt.Sscanf(string(data), "%d", &pid); err == nil {
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no pid ever landed in %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitExit runs script to completion and returns the Wait error.
func waitExit(t *testing.T, script string) error {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	return cmd.Wait()
}

// TestConfigurePutsTheChildInItsOwnGroup pins the group identity: the
// child's pgid equals its own pid, so a group-wide signal cannot leak to
// or come from the daemon's group.
func TestConfigurePutsTheChildInItsOwnGroup(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("sleep", "30")
	procgroup.Configure(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		procgroup.Kill(cmd, 100*time.Millisecond)
		_ = cmd.Wait()
	})
	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("getpgid: %v", err)
	}
	if pgid != cmd.Process.Pid {
		t.Fatalf("child pgid = %d, want its own pid %d", pgid, cmd.Process.Pid)
	}
}

// TestKillReachesAnOrphanedGrandchild pins the reason the package exists:
// the parent exits at once, the grandchild inherits the group and keeps
// running orphaned, and a cancellation on the finished command still kills
// it. The parent's script must not wait on the grandchild — a parent that
// waits would have the grandchild die of old age before the kill lands.
func TestKillReachesAnOrphanedGrandchild(t *testing.T) {
	t.Parallel()
	pids := filepath.Join(t.TempDir(), "pids")
	script := "sleep 30 & echo $! > " + pids + "; exit 0"
	cmd := exec.Command("sh", "-c", script)
	procgroup.Configure(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	// The parent's exit orphans the group; the grandchild keeps it alive.
	grand := pidOf(t, pids)
	if err := syscall.Kill(grand, 0); err != nil {
		t.Fatalf("the grandchild is already gone: %v", err)
	}
	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()
	select {
	case err := <-waitErr:
		if err != nil {
			t.Fatalf("the parent did not exit cleanly: %v", err)
		}
	case <-time.After(5 * time.Second):
		procgroup.Kill(cmd, 100*time.Millisecond)
		t.Fatal("the parent did not exit on its own within 5s")
	}
	// The grandchild must still be running, or the fixture is degenerate.
	if err := syscall.Kill(grand, 0); err != nil {
		t.Fatalf("the grandchild died with the parent: %v", err)
	}
	// The cancellation lands on the orphaned group, not a live process.
	procgroup.Kill(cmd, 300*time.Millisecond)
	awaitGone(t, grand, "the orphaned grandchild")
}

// TestKillEscalatesTermToKillAfterTheGrace pins the documented sequence: a
// child that ignores SIGTERM dies by SIGKILL, and only after the grace
// elapsed.
func TestKillEscalatesTermToKillAfterTheGrace(t *testing.T) {
	t.Parallel()
	pids := filepath.Join(t.TempDir(), "pids")
	script := "trap '' TERM; echo $$ > " + pids + "; sleep 30"
	cmd := exec.Command("sh", "-c", script)
	procgroup.Configure(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	pid := pidOf(t, pids)
	start := time.Now()
	procgroup.Kill(cmd, 200*time.Millisecond)
	err := cmd.Wait()
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("the trapped child must die, not exit cleanly")
	}
	if elapsed < 200*time.Millisecond {
		t.Fatalf("the escalation killed at %s, before the 200ms grace elapsed", elapsed)
	}
	state, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("the trapped child died as %T, want an exit error", err)
	}
	if name, ok := procgroup.SignalName(state.ProcessState); !ok || name != "SIGKILL" {
		t.Fatalf("the child died as %q (ok %v), want SIGKILL", name, ok)
	}
	awaitGone(t, pid, "the trapped child")
}

// TestKillLeavesAFinishedChildAlone pins the no-op cases: a nil command, a
// command without a process, and a child that already exited cleanly all
// come back without a panic or an error.
func TestKillLeavesAFinishedChildAlone(t *testing.T) {
	t.Parallel()
	procgroup.Kill(nil, 50*time.Millisecond)
	procgroup.Kill(&exec.Cmd{}, 50*time.Millisecond)

	cmd := exec.Command("sh", "-c", "exit 0")
	procgroup.Configure(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the child exited uncleanly: %v", err)
	}
	procgroup.Kill(cmd, 50*time.Millisecond) // must not panic
}

// TestExitStatusMapsTheWaitOutcomes pins the mapping: nil is 0, a plain
// exit carries its code, a signal carries its name, and a non-wait error
// carries nothing.
func TestExitStatusMapsTheWaitOutcomes(t *testing.T) {
	t.Parallel()

	code, signal := procgroup.ExitStatus(nil)
	if code == nil || *code != 0 || signal != "" {
		t.Fatalf("nil wait = (%v, %q), want (0, \"\")", code, signal)
	}

	waitErr := waitExit(t, "exit 3")
	code, signal = procgroup.ExitStatus(waitErr)
	if code == nil || *code != 3 || signal != "" {
		t.Fatalf("exit 3 = (%v, %q), want (3, \"\")", code, signal)
	}

	kill9 := exec.Command("sleep", "30")
	if err := kill9.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	_ = kill9.Process.Kill()
	waitErr = kill9.Wait()
	code, signal = procgroup.ExitStatus(waitErr)
	if code != nil || signal == "" {
		t.Fatalf("SIGKILL death = (%v, %q), want (nil, a signal name)", code, signal)
	}
	if signal != "SIGKILL" {
		t.Fatalf("the signal name is %q, want SIGKILL", signal)
	}

	code, signal = procgroup.ExitStatus(errors.New("not a wait error"))
	if code != nil || signal != "" {
		t.Fatalf("a plain error = (%v, %q), want (nil, \"\")", code, signal)
	}
}
