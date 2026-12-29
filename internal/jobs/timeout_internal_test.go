//go:build unix

package jobs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/procgroup"
	"github.com/ijkzen/artemis/internal/state"
)

type timeoutMarkerStore struct {
	mu      sync.Mutex
	puts    int
	updates []state.BackgroundStatus
	outputs []string
	errors  []string
}

func (s *timeoutMarkerStore) PutBackgroundNotification(_ context.Context, rec state.BackgroundNotification) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.Status != state.BackgroundStatusRunning {
		return nil
	}
	s.puts++
	return nil
}

func (s *timeoutMarkerStore) UpdateBackgroundNotification(_ context.Context, _ string, status state.BackgroundStatus, output, errText string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updates = append(s.updates, status)
	s.outputs = append(s.outputs, output)
	s.errors = append(s.errors, errText)
	return nil
}

func (s *timeoutMarkerStore) DeleteBackgroundNotification(context.Context, string) error { return nil }

func (s *timeoutMarkerStore) snapshot() (int, []state.BackgroundStatus, []string, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.puts, append([]state.BackgroundStatus(nil), s.updates...),
		append([]string(nil), s.outputs...), append([]string(nil), s.errors...)
}

// Invariant (#18): when the foreground timeout latches before a concurrent
// handoff converts the job, the converted background job still settles
// completed (never failed/cancelled/error), persists one running marker and one
// completed update, and emits exactly one OnComplete carrying the tail.
func TestHandoffAfterTimeoutLatchSettlesCompletedAndNotifiesOnce(t *testing.T) {
	t.Parallel()

	store := &timeoutMarkerStore{}
	completions := make(chan Completion, 4)
	m := New(Options{
		Dir:             filepath.Join(t.TempDir(), "logs"),
		BackgroundStore: store,
		OnComplete:      func(c Completion) bool { completions <- c; return true },
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.Shutdown(ctx)
	})

	snap, err := m.StartForeground(StartRequest{
		SessionID: "ses_race", WorkspaceID: "ws_race", Command: "echo RACE_START; sleep 30",
		ShellPath: "/bin/sh", ShellArgs: []string{"-c"}, Workdir: t.TempDir(), TimeoutMs: 60000,
	})
	if err != nil {
		t.Fatalf("StartForeground: %v", err)
	}
	j := m.lookup("ses_race", snap.ID)
	if j == nil {
		t.Fatal("foreground job missing from registry")
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		data, readErr := os.ReadFile(snap.OutputPath)
		if readErr == nil && strings.Contains(string(data), "RACE_START") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("job never wrote RACE_START to its log")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Latch the timeout outcome exactly as j.timeout() does, without stopping
	// the timer yet, so handoff deterministically races a settled timeout.
	j.mu.Lock()
	j.timedOut = true
	j.cancelRequested = true
	j.mu.Unlock()

	converted, err := m.BackgroundAll("ses_race")
	if err != nil || len(converted) != 1 {
		t.Fatalf("BackgroundAll = %+v, %v; want 1 converted job", converted, err)
	}
	markerID := converted[0].NotificationID
	if markerID == "" {
		t.Fatal("converted job has no marker ID")
	}

	// Deliver the timeout's process-group kill now that handoff is published.
	procgroup.Kill(j.cmd, 100*time.Millisecond)

	select {
	case c := <-completions:
		if c.Status != StatusCompleted || !c.TimedOut || c.NotificationID != markerID {
			t.Fatalf("completion = %+v, want completed timed-out with marker %s", c, markerID)
		}
		if !strings.Contains(c.Tail, "RACE_START") {
			t.Fatalf("completion tail = %q, want RACE_START", c.Tail)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("converted timed-out job never emitted OnComplete")
	}

	puts, statuses, outputs, errs := store.snapshot()
	if puts != 1 {
		t.Fatalf("marker puts = %d, want 1", puts)
	}
	if len(statuses) != 1 || statuses[0] != state.BackgroundStatusCompleted || errs[0] != "" ||
		!strings.Contains(outputs[0], "RACE_START") {
		t.Fatalf("marker updates = statuses %v errors %v outputs %q, want one completed update", statuses, errs, outputs)
	}
	select {
	case extra := <-completions:
		t.Fatalf("duplicate OnComplete: %+v", extra)
	case <-time.After(50 * time.Millisecond):
	}
}
