//go:build unix

package jobs_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/state"
)

// shellPath returns bash when available, then sh.
func shellPath(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"bash", "sh"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		absolute, err := filepath.Abs(path)
		if err == nil {
			return absolute
		}
	}
	t.Skip("no bash or sh available")
	return ""
}

type fixture struct {
	manager     *jobs.Manager
	completions chan jobs.Completion
	dir         string
}

func newFixture(t *testing.T, limits jobs.Limits) *fixture {
	t.Helper()
	dir := t.TempDir()
	completions := make(chan jobs.Completion, 512)
	manager := jobs.New(jobs.Options{
		Dir:    dir,
		Limits: limits,
		OnComplete: func(completion jobs.Completion) bool {
			completions <- completion
			return true
		},
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = manager.Shutdown(ctx)
	})
	return &fixture{manager: manager, completions: completions, dir: dir}
}

func (f *fixture) start(t *testing.T, session, workspace, command string) *jobs.Snapshot {
	t.Helper()
	snapshot, err := f.manager.Start(jobs.StartRequest{
		SessionID: session, WorkspaceID: workspace, ToolCallID: "call_test",
		Command: command, ShellPath: shellPath(t), ShellArgs: []string{"-c"},
		Workdir: t.TempDir(), Env: os.Environ(),
	})
	if err != nil {
		t.Fatalf("Start(%q): %v", command, err)
	}
	return snapshot
}

func (f *fixture) wait(t *testing.T) jobs.Completion {
	t.Helper()
	select {
	case completion := <-f.completions:
		return completion
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for a job completion")
		return jobs.Completion{}
	}
}

func TestJobStreamsOutputAndCompletes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, jobs.Limits{})
	snapshot := f.start(t, "ses_1", "ws_1", "printf 'one\\ntwo\\n'")
	if snapshot.Status != jobs.StatusRunning {
		t.Fatalf("start status = %s, want running", snapshot.Status)
	}
	if snapshot.OutputPath == "" || filepath.Dir(snapshot.OutputPath) != f.dir {
		t.Fatalf("output path = %q, want a file under %q", snapshot.OutputPath, f.dir)
	}
	completion := f.wait(t)
	if completion.Status != jobs.StatusCompleted {
		t.Fatalf("status = %s, want completed", completion.Status)
	}
	if completion.ExitCode == nil || *completion.ExitCode != 0 {
		t.Fatalf("exit code = %v, want 0", completion.ExitCode)
	}
	if !strings.Contains(completion.Tail, "one\ntwo") {
		t.Fatalf("tail = %q, want the command output", completion.Tail)
	}
	data, err := os.ReadFile(completion.OutputPath)
	if err != nil {
		t.Fatalf("read output file: %v", err)
	}
	if string(data) != "one\ntwo\n" {
		t.Fatalf("file = %q, want the full output", data)
	}
	detail, err := f.manager.Get("ses_1", completion.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !strings.Contains(detail.Output, "one") || detail.OutputBytes != 8 {
		t.Fatalf("detail = %+v", detail)
	}
}

func TestJobRingAndFileCaps(t *testing.T) {
	t.Parallel()
	f := newFixture(t, jobs.Limits{RingBytes: 64, FileBytes: 128})
	f.start(t, "ses_1", "ws_1", "printf '%0500d' 0")
	completion := f.wait(t)
	if completion.OutputBytes != 500 {
		t.Fatalf("output bytes = %d, want 500", completion.OutputBytes)
	}
	if !completion.Truncated {
		t.Fatal("a 500-byte file over a 128-byte cap was not truncated")
	}
	detail, err := f.manager.Get("ses_1", completion.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(detail.Output) > 64 {
		t.Fatalf("ring output = %d bytes, want at most 64", len(detail.Output))
	}
	data, err := os.ReadFile(completion.OutputPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if len(data) > 128 {
		t.Fatalf("file size = %d, want at most the 128-byte cap", len(data))
	}
	if !strings.HasSuffix(string(data), "[output truncated]") {
		t.Fatalf("capped file does not end with the marker: %q", data)
	}
}

func TestJobOutputIsNormalized(t *testing.T) {
	t.Parallel()
	f := newFixture(t, jobs.Limits{})
	f.start(t, "ses_1", "ws_1", `printf '\033[31mred\033[0m\r\nprogress 10%%\rprogress 20%%\n'`)
	completion := f.wait(t)
	want := "red\nprogress 20%\n"
	if completion.Tail != want {
		t.Fatalf("tail = %q, want %q", completion.Tail, want)
	}
	data, err := os.ReadFile(completion.OutputPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if string(data) != want {
		t.Fatalf("file = %q, want normalized text %q", data, want)
	}
	detail, err := f.manager.Get("ses_1", completion.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if detail.Output != want {
		t.Fatalf("ring = %q, want %q", detail.Output, want)
	}
}

// OpenCode V2 Job.start / Shell.create have no active-count admission cap
// (ADR-0040): starting beyond the retired 16-per-session and 64-global numbers
// must never fail, and WorkspaceCount/List reflect live status rather than
// drift-prone counters.
func TestBackgroundJobStartsHaveNoSessionOrGlobalCountCap(t *testing.T) {
	t.Parallel()
	f := newFixture(t, jobs.Limits{})
	const n1, n2 = 40, 35 // n1 > 16 retired session cap; n1+n2 = 75 > 64 retired global cap
	for i := 0; i < n1; i++ {
		f.start(t, "ses_1", "ws_1", "sleep 30")
	}
	for i := 0; i < n2; i++ {
		f.start(t, "ses_2", "ws_1", "sleep 30")
	}
	if got := f.manager.WorkspaceCount("ws_1"); got != n1+n2 {
		t.Fatalf("WorkspaceCount = %d, want %d", got, n1+n2)
	}
	if got := len(f.manager.List("ses_1")); got != n1 {
		t.Fatalf("List(ses_1) = %d, want %d", got, n1)
	}
	if got := len(f.manager.List("ses_2")); got != n2 {
		t.Fatalf("List(ses_2) = %d, want %d", got, n2)
	}

	// Deleting one session cancels and forgets only its jobs; live status-based
	// counting must immediately reflect the remaining session without leaks.
	f.manager.DeleteSession("ses_1")
	if got := f.manager.List("ses_1"); len(got) != 0 {
		t.Fatalf("List after DeleteSession = %d, want 0", len(got))
	}
	if got := f.manager.WorkspaceCount("ws_1"); got != n2 {
		t.Fatalf("WorkspaceCount after DeleteSession = %d, want %d (no leaked counts)", got, n2)
	}
	f.manager.DeleteSession("ses_2")
	if got := f.manager.WorkspaceCount("ws_1"); got != 0 {
		t.Fatalf("WorkspaceCount after deleting both sessions = %d, want 0", got)
	}
}

func TestJobCancel(t *testing.T) {
	t.Parallel()
	f := newFixture(t, jobs.Limits{})
	snapshot := f.start(t, "ses_1", "ws_1", "sleep 30")
	if !f.manager.Cancel("ses_1", snapshot.ID) {
		t.Fatal("Cancel reported false for a running job")
	}
	completion := f.wait(t)
	if completion.Status != jobs.StatusCancelled {
		t.Fatalf("status = %s, want cancelled", completion.Status)
	}
	if completion.ExitCode != nil {
		t.Fatalf("a killed job reported exit code %v", *completion.ExitCode)
	}
}

func TestJobTimeout(t *testing.T) {
	t.Parallel()
	f := newFixture(t, jobs.Limits{})
	_, err := f.manager.Start(jobs.StartRequest{
		SessionID: "ses_1", WorkspaceID: "ws_1", Command: "echo before-timeout; sleep 30",
		ShellPath: shellPath(t), ShellArgs: []string{"-c"}, Workdir: t.TempDir(),
		TimeoutMs: 100,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Invariant (#18): a timed-out job settles completed with TimedOut=true and
	// the pre-timeout output in its tail, never StatusFailed.
	completion := f.wait(t)
	if completion.Status != jobs.StatusCompleted || !completion.TimedOut {
		t.Fatalf("completion = %+v, want completed and timed out", completion)
	}
	if !strings.Contains(completion.Tail, "before-timeout") {
		t.Fatalf("timeout tail = %q, want partial output", completion.Tail)
	}
	bgStatus, output, errText := jobs.BackgroundResult(completion.Snapshot, completion.Tail)
	if bgStatus != state.BackgroundStatusCompleted || errText != "" || !strings.Contains(output, "before-timeout") {
		t.Fatalf("BackgroundResult = (%q, %q, %q), want completed output without error", bgStatus, output, errText)
	}
}

func TestJobRetainsRecentFinished(t *testing.T) {
	t.Parallel()
	f := newFixture(t, jobs.Limits{RecentFinished: 1})
	f.start(t, "ses_1", "ws_1", "true")
	first := f.wait(t)
	f.start(t, "ses_1", "ws_1", "true")
	second := f.wait(t)

	// Delivery is handed to completions inside OnComplete and manager history
	// bookkeeping completes immediately after OnComplete returns; poll briefly
	// for the settled history instead of racing microseconds.
	deadline := time.Now().Add(5 * time.Second)
	var list []jobs.Snapshot
	for time.Now().Before(deadline) {
		list = f.manager.List("ses_1")
		if len(list) == 1 && list[0].ID == second.ID {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if len(list) != 1 || list[0].ID != second.ID {
		t.Fatalf("list = %+v, want only newest job %s retained", list, second.ID)
	}
	if _, err := f.manager.Get("ses_1", first.ID); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("evicted job Get = %v, want ErrNotFound", err)
	}
}
