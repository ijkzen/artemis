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
	completions := make(chan jobs.Completion, 32)
	manager := jobs.New(jobs.Options{
		Dir:    dir,
		Limits: limits,
		OnComplete: func(completion jobs.Completion) {
			completions <- completion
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

func TestJobLimits(t *testing.T) {
	t.Parallel()
	f := newFixture(t, jobs.Limits{ActivePerSession: 1, ActiveGlobal: 4})
	f.start(t, "ses_1", "ws_1", "sleep 0.3")
	_, err := f.manager.Start(jobs.StartRequest{
		SessionID: "ses_1", WorkspaceID: "ws_1", Command: "true",
		ShellPath: shellPath(t), ShellArgs: []string{"-c"}, Workdir: t.TempDir(),
	})
	if !errors.Is(err, jobs.ErrLimit) {
		t.Fatalf("second start = %v, want ErrLimit", err)
	}
	f.wait(t)
	f.start(t, "ses_1", "ws_1", "true")
	f.wait(t)
}

func TestJobGlobalLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t, jobs.Limits{ActivePerSession: 2, ActiveGlobal: 1})
	f.start(t, "ses_1", "ws_1", "sleep 0.3")
	_, err := f.manager.Start(jobs.StartRequest{
		SessionID: "ses_2", WorkspaceID: "ws_1", Command: "true",
		ShellPath: shellPath(t), ShellArgs: []string{"-c"}, Workdir: t.TempDir(),
	})
	if !errors.Is(err, jobs.ErrLimit) {
		t.Fatalf("global limit = %v, want ErrLimit", err)
	}
	f.wait(t)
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

	list := f.manager.List("ses_1")
	if len(list) != 1 {
		t.Fatalf("list = %d jobs, want 1 retained", len(list))
	}
	if list[0].ID != second.ID {
		t.Fatalf("retained job = %s, want the newest %s", list[0].ID, second.ID)
	}
	if _, err := f.manager.Get("ses_1", first.ID); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("evicted job Get = %v, want ErrNotFound", err)
	}
}
