//go:build unix

package jobs_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/state"
)

type bgUpdateCall struct {
	notificationID string
	status         state.BackgroundStatus
	output         string
	errText        string
}

type recordingBackgroundStore struct {
	mu      sync.Mutex
	order   []string
	puts    []state.BackgroundNotification
	updates []bgUpdateCall
	deletes []string
	putErr  error
	onPut   func(state.BackgroundNotification)
}

func (s *recordingBackgroundStore) PutBackgroundNotification(_ context.Context, rec state.BackgroundNotification) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.order = append(s.order, "put")
	if s.putErr != nil {
		return s.putErr
	}
	s.puts = append(s.puts, rec)
	if s.onPut != nil {
		s.onPut(rec)
	}
	return nil
}

func (s *recordingBackgroundStore) UpdateBackgroundNotification(_ context.Context, notificationID string, status state.BackgroundStatus, output, errText string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.order = append(s.order, "update")
	s.updates = append(s.updates, bgUpdateCall{notificationID: notificationID, status: status, output: output, errText: errText})
	return nil
}

func (s *recordingBackgroundStore) DeleteBackgroundNotification(_ context.Context, notificationID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.order = append(s.order, "delete")
	s.deletes = append(s.deletes, notificationID)
	return nil
}

func (s *recordingBackgroundStore) snapshot() ([]string, []state.BackgroundNotification, []bgUpdateCall, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.order...), append([]state.BackgroundNotification(nil), s.puts...),
		append([]bgUpdateCall(nil), s.updates...), append([]string(nil), s.deletes...)
}

// A background job persists its running marker before the process spawns and
// persists its terminal status/result before OnComplete delivers it.
func TestBackgroundStorePersistsBeforeSpawnAndComplete(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	canary := filepath.Join(workDir, "process-ran")
	store := &recordingBackgroundStore{}
	store.onPut = func(rec state.BackgroundNotification) {
		if _, err := os.Stat(canary); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("canary exists at Put time (process ran before marker persisted): err=%v", err)
		}
	}

	manager := jobs.New(jobs.Options{
		Dir:             filepath.Join(t.TempDir(), "logs"),
		BackgroundStore: store,
		OnComplete: func(c jobs.Completion) bool {
			store.mu.Lock()
			store.order = append(store.order, "complete")
			store.mu.Unlock()
			return true
		},
	})

	snap, err := manager.Start(jobs.StartRequest{
		SessionID: "ses_bg1", WorkspaceID: "ws_bg1", Command: "printf 'hello-job\\n'; touch " + canary,
		ShellPath: "/bin/sh", ShellArgs: []string{"-c"}, Workdir: workDir,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if snap.NotificationID == "" {
		t.Fatal("Snapshot.NotificationID empty with BackgroundStore configured")
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		order, _, updates, _ := store.snapshot()
		if len(order) >= 3 && len(updates) > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	order, puts, updates, _ := store.snapshot()
	if len(puts) != 1 || puts[0].Status != state.BackgroundStatusRunning || puts[0].SessionID != "ses_bg1" {
		t.Fatalf("puts = %+v, want 1 running shell marker", puts)
	}
	if len(updates) != 1 || updates[0].notificationID != snap.NotificationID ||
		updates[0].status != state.BackgroundStatusCompleted {
		t.Fatalf("updates = %+v, want completed for %s", updates, snap.NotificationID)
	}
	wantOrder := []string{"put", "update", "complete"}
	if len(order) < 3 || order[0] != wantOrder[0] || order[1] != wantOrder[1] || order[2] != wantOrder[2] {
		t.Fatalf("persist order = %v, want put -> update -> complete", order)
	}
	if _, err := os.Stat(canary); err != nil {
		t.Fatalf("process did not run: %v", err)
	}
}

// A failed marker write prevents the background process from starting at all.
func TestBackgroundStorePutFailureBlocksProcessStart(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	canary := filepath.Join(workDir, "should-not-exist")
	store := &recordingBackgroundStore{putErr: errors.New("injected sqlite failure")}
	manager := jobs.New(jobs.Options{Dir: filepath.Join(t.TempDir(), "logs"), BackgroundStore: store})

	_, err := manager.Start(jobs.StartRequest{
		SessionID: "ses_bg2", WorkspaceID: "ws_bg2", Command: "touch " + canary,
		ShellPath: "/bin/sh", ShellArgs: []string{"-c"}, Workdir: workDir,
	})
	if err == nil {
		t.Fatal("Start succeeded despite marker persistence failure")
	}
	if list := manager.List("ses_bg2"); len(list) != 0 {
		t.Fatalf("jobs list = %+v, want empty", list)
	}
	if _, statErr := os.Stat(canary); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("process ran without durable marker: %v", statErr)
	}
	_, puts, _, _ := store.snapshot()
	if len(puts) != 0 {
		t.Fatalf("failed Put recorded %d puts", len(puts))
	}
}

// A process spawn failure after the marker persisted removes the marker so a
// future restart never reports a phantom job.
func TestBackgroundStoreSpawnFailureDropsMarker(t *testing.T) {
	t.Parallel()

	store := &recordingBackgroundStore{}
	manager := jobs.New(jobs.Options{Dir: t.TempDir(), BackgroundStore: store})

	_, err := manager.Start(jobs.StartRequest{
		SessionID: "ses_bg3", WorkspaceID: "ws_bg3", Command: "echo hi",
		ShellPath: filepath.Join(t.TempDir(), "missing-shell"), ShellArgs: []string{"-c"},
		Workdir: t.TempDir(),
	})
	if err == nil {
		t.Fatal("Start succeeded with nonexistent shell path")
	}
	order, puts, updates, deletes := store.snapshot()
	if len(puts) != 1 || len(deletes) != 1 || deletes[0] != puts[0].NotificationID {
		t.Fatalf("puts=%d deletes=%v, want one put followed by marker delete", len(puts), deletes)
	}
	if len(updates) != 0 || len(order) != 2 || order[1] != "delete" {
		t.Fatalf("unexpected order %v after spawn failure", order)
	}
}

// Shutdown persists the cancelled terminal status but suppresses OnComplete
// so the next process's restart recovery delivers it once instead.
func TestBackgroundShutdownPersistsStatusWithoutComplete(t *testing.T) {
	t.Parallel()

	store := &recordingBackgroundStore{}
	completed := make(chan jobs.Completion, 4)
	manager := jobs.New(jobs.Options{
		Dir:             t.TempDir(),
		BackgroundStore: store,
		OnComplete:      func(c jobs.Completion) bool { completed <- c; return true },
	})

	snap, err := manager.Start(jobs.StartRequest{
		SessionID: "ses_bg4", WorkspaceID: "ws_bg4", Command: "sleep 30",
		ShellPath: "/bin/sh", ShellArgs: []string{"-c"}, Workdir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := manager.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	_, _, updates, _ := store.snapshot()
	if len(updates) != 1 || updates[0].notificationID != snap.NotificationID ||
		updates[0].status != state.BackgroundStatusCancelled {
		t.Fatalf("shutdown updates = %+v, want one persisted cancelled status", updates)
	}
	select {
	case c := <-completed:
		t.Fatalf("OnComplete fired during shutdown for %s", c.ID)
	case <-time.After(50 * time.Millisecond):
	}
}

// A timed-out background job moves its marker running -> completed (never
// error), carries the bounded tail in output, and notifies once (#18).
func TestBackgroundJobTimeoutPersistsCompletedMarkerAndNotifiesOnce(t *testing.T) {
	t.Parallel()

	store := &recordingBackgroundStore{}
	completed := make(chan jobs.Completion, 4)
	manager := jobs.New(jobs.Options{
		Dir:             t.TempDir(),
		BackgroundStore: store,
		OnComplete:      func(c jobs.Completion) bool { completed <- c; return true },
	})
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })

	snap, err := manager.Start(jobs.StartRequest{
		SessionID: "ses_bg_timeout", WorkspaceID: "ws_bg_timeout", Command: "printf 'partial-line\\n'; sleep 30",
		ShellPath: "/bin/sh", ShellArgs: []string{"-c"}, Workdir: t.TempDir(), TimeoutMs: 120,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	select {
	case c := <-completed:
		if c.ID != snap.ID || c.Status != jobs.StatusCompleted || !c.TimedOut {
			t.Fatalf("completion = %+v, want completed with TimedOut", c)
		}
		if !strings.Contains(c.Tail, "partial-line") {
			t.Fatalf("completion tail = %q, want partial-line", c.Tail)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed-out background job never completed")
	}

	_, puts, updates, _ := store.snapshot()
	if len(puts) != 1 || puts[0].Status != state.BackgroundStatusRunning {
		t.Fatalf("marker puts = %+v, want one running marker", puts)
	}
	if len(updates) != 1 || updates[0].notificationID != snap.NotificationID ||
		updates[0].status != state.BackgroundStatusCompleted || updates[0].errText != "" ||
		!strings.Contains(updates[0].output, "partial-line") {
		t.Fatalf("marker updates = %+v, want one completed update with tail output and empty error", updates)
	}
	text := jobs.NotificationText(snap.ID, snap.Command, updates[0].status, updates[0].output, updates[0].errText)
	if !strings.Contains(text, `state="completed"`) || strings.Contains(text, `state="error"`) {
		t.Fatalf("notification text = %q, want state=completed", text)
	}
	select {
	case extra := <-completed:
		t.Fatalf("duplicate OnComplete for timed-out background job: %+v", extra)
	default:
	}
}
