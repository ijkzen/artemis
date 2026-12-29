//go:build unix

package jobs_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/state"
)

type blockOutcome struct {
	snap        *jobs.Snapshot
	backgroundd bool
	err         error
}

func waitForLogText(t *testing.T, path, needle string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(data), needle) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("log %s never contained %q", path, needle)
}

// A foreground shell persists no marker while blocked; BackgroundAll persists
// one running marker before unblocking Block, disables the timeout, and the
// still-running process completes into one terminal marker update and one
// OnComplete notification.
func TestForegroundJobHandoffPersistsMarkerAtConversionAndNotifiesOnce(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	release := filepath.Join(workDir, "release")
	store := &recordingBackgroundStore{}
	completions := make(chan jobs.Completion, 4)
	manager := jobs.New(jobs.Options{
		Dir:             filepath.Join(workDir, "logs"),
		BackgroundStore: store,
		OnComplete: func(c jobs.Completion) bool {
			completions <- c
			return true
		},
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = manager.Shutdown(ctx)
	})

	snap, err := manager.StartForeground(jobs.StartRequest{
		SessionID: "ses_fg", WorkspaceID: "ws_fg", Command: "echo READY; while [ ! -f " + release + " ]; do sleep 0.02; done; echo AFTER",
		ShellPath: "/bin/sh", ShellArgs: []string{"-c"}, Workdir: workDir, TimeoutMs: 30000,
	})
	if err != nil {
		t.Fatalf("StartForeground: %v", err)
	}
	if snap.NotificationID != "" {
		t.Fatalf("foreground start NotificationID = %q, want empty before handoff", snap.NotificationID)
	}
	waitForLogText(t, snap.OutputPath, "READY")
	_, puts, _, _ := store.snapshot()
	if len(puts) != 0 {
		t.Fatalf("foreground start persisted markers: %+v", puts)
	}

	blockedCh := make(chan blockOutcome, 1)
	go func() {
		got, bg, blockErr := manager.Block(context.Background(), "ses_fg", snap.ID)
		blockedCh <- blockOutcome{snap: got, backgroundd: bg, err: blockErr}
	}()

	converted, err := manager.BackgroundAll("ses_fg")
	if err != nil || len(converted) != 1 {
		t.Fatalf("BackgroundAll = %+v, %v; want 1 converted", converted, err)
	}
	markerID := converted[0].NotificationID
	if markerID == "" {
		t.Fatal("converted shell has no marker ID")
	}
	_, puts, _, _ = store.snapshot()
	if len(puts) != 1 || puts[0].NotificationID != markerID || puts[0].Status != state.BackgroundStatusRunning {
		t.Fatalf("markers at handoff = %+v, want one running marker", puts)
	}

	select {
	case got := <-blockedCh:
		if got.err != nil || !got.backgroundd || got.snap.Status != jobs.StatusRunning {
			t.Fatalf("Block after handoff = %+v (%v), want backgrounded running", got, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Block did not unblock on handoff")
	}

	// Process is still alive and blocked on its release file, not killed by handoff.
	detail, err := manager.Get("ses_fg", snap.ID)
	if err != nil || detail.Status != jobs.StatusRunning {
		t.Fatalf("job after handoff = %+v (%v), want still running", detail, err)
	}
	again, err := manager.BackgroundAll("ses_fg")
	if err != nil || len(again) != 0 {
		t.Fatalf("second BackgroundAll = %+v, %v; want no-op", again, err)
	}
	_, puts, _, _ = store.snapshot()
	if len(puts) != 1 {
		t.Fatalf("second BackgroundAll persisted another marker: %+v", puts)
	}

	if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case completion := <-completions:
		if completion.ID != snap.ID || completion.Status != jobs.StatusCompleted ||
			completion.NotificationID != markerID || !strings.Contains(completion.Tail, "AFTER") {
			t.Fatalf("completion = %+v", completion)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("converted job never completed after release")
	}
	_, _, updates, _ := store.snapshot()
	if len(updates) != 1 || updates[0].notificationID != markerID || updates[0].status != state.BackgroundStatusCompleted {
		t.Fatalf("marker updates = %+v, want one completed update", updates)
	}
	select {
	case extra := <-completions:
		t.Fatalf("duplicate OnComplete for converted job: %+v", extra)
	default:
	}
}

// A foreground job that finishes without conversion leaves no marker and emits
// no background completion notification.
func TestForegroundJobWithoutHandoffDoesNotNotify(t *testing.T) {
	t.Parallel()

	store := &recordingBackgroundStore{}
	completions := make(chan jobs.Completion, 4)
	manager := jobs.New(jobs.Options{
		Dir:             t.TempDir(),
		BackgroundStore: store,
		OnComplete:      func(c jobs.Completion) bool { completions <- c; return true },
	})
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })

	snap, err := manager.StartForeground(jobs.StartRequest{
		SessionID: "ses_plain", WorkspaceID: "ws_plain", Command: "printf done",
		ShellPath: "/bin/sh", ShellArgs: []string{"-c"}, Workdir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	got, bg, err := manager.Block(context.Background(), "ses_plain", snap.ID)
	if err != nil || bg || got.Status != jobs.StatusCompleted {
		t.Fatalf("Block = %+v, bg=%v, err=%v; want finished foreground", got, bg, err)
	}
	_, puts, updates, _ := store.snapshot()
	if len(puts) != 0 || len(updates) != 0 {
		t.Fatalf("unconverted foreground touched markers: puts=%+v updates=%+v", puts, updates)
	}
	select {
	case extra := <-completions:
		t.Fatalf("unconverted foreground emitted OnComplete: %+v", extra)
	default:
	}
	if list := manager.List("ses_plain"); len(list) != 0 {
		t.Fatalf("unconverted foreground listed as background job: %+v", list)
	}
}

// Cancelling a foreground Block before handoff kills the unconverted process.
func TestForegroundJobBlockCancelKillsProcess(t *testing.T) {
	t.Parallel()

	manager := jobs.New(jobs.Options{Dir: t.TempDir()})
	defer func() { _ = manager.Shutdown(context.Background()) }()
	snap, err := manager.StartForeground(jobs.StartRequest{
		SessionID: "ses_cancel", WorkspaceID: "ws_cancel", Command: "sleep 30",
		ShellPath: "/bin/sh", ShellArgs: []string{"-c"}, Workdir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, bg, err := manager.Block(ctx, "ses_cancel", snap.ID)
	if bg || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Block cancel = bg=%v err=%v, want DeadlineExceeded without handoff", bg, err)
	}
}
