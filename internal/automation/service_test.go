package automation_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/automation"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

type fakeDispatcher struct {
	mu      sync.Mutex
	store   *state.Store
	fail    bool
	calls   []state.AutomationRun
	created []string
}

func (f *fakeDispatcher) DispatchAutomation(ctx context.Context, task state.Automation, run state.AutomationRun) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, run)
	f.mu.Unlock()
	if f.fail {
		return "", errors.New("provider offline")
	}
	if f.store != nil {
		session, err := f.store.CreateSession(ctx, task.WorkspaceID, task.Title)
		if err != nil {
			return "", err
		}
		f.mu.Lock()
		f.created = append(f.created, session.ID)
		f.mu.Unlock()
		return session.ID, nil
	}
	return "ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc", nil
}

func (f *fakeDispatcher) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeDispatcher) setFail(fail bool) {
	f.mu.Lock()
	f.fail = fail
	f.mu.Unlock()
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newServiceHarness(t *testing.T) (*automation.Service, *state.Store, *fakeDispatcher, *clock, string) {
	t.Helper()
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("open state: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	root := t.TempDir()
	workspace, err := store.RegisterWorkspace(context.Background(), root)
	if err != nil {
		t.Fatalf("register workspace: %v", err)
	}
	dispatcher := &fakeDispatcher{store: store}
	clk := &clock{now: time.Date(2026, time.December, 17, 10, 0, 0, 0, time.Local)}
	service := automation.New(store, dispatcher, automation.Options{Now: clk.Now, MaxDispatchAttempts: 2})
	return service, store, dispatcher, clk, workspace.ID
}

func TestServiceCreateUpdateAndLimit(t *testing.T) {
	t.Parallel()
	service, _, _, _, workspaceID := newServiceHarness(t)
	ctx := context.Background()
	created, err := service.Create(ctx, automation.CreateInput{
		WorkspaceID: workspaceID, Title: " Daily digest ", Prompt: " Summarize ",
		CronExpr: "0 9 * * *", Recurring: true, Model: "anthropic/claude-test",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Title != "Daily digest" || created.Prompt != "Summarize" {
		t.Errorf("trimmed fields = %q / %q", created.Title, created.Prompt)
	}
	wantNext := time.Date(2026, time.December, 18, 9, 0, 0, 0, time.Local).UnixMilli()
	if created.NextRunAt == nil || *created.NextRunAt != wantNext {
		t.Errorf("next = %v, want %v", created.NextRunAt, wantNext)
	}
	if created.LifecycleStatus != state.AutomationActive || !created.Enabled || created.RunCount != 0 {
		t.Errorf("new task state = %+v", created)
	}

	updated, err := service.Update(ctx, created.ID, automation.UpdateInput{
		Title: "Renamed", Prompt: "New prompt", CronExpr: "30 8 * * 1-5",
		Recurring: true, Model: "anthropic/claude-test",
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Title != "Renamed" || updated.CronExpr != "30 8 * * 1-5" {
		t.Errorf("updated = %+v", updated)
	}
	wantNext = time.Date(2026, time.December, 18, 8, 30, 0, 0, time.Local).UnixMilli()
	if updated.NextRunAt == nil || *updated.NextRunAt != wantNext {
		t.Errorf("updated next = %v, want %v", updated.NextRunAt, wantNext)
	}

	if _, err := service.Update(ctx, created.ID, automation.UpdateInput{
		Title: "Bad", Prompt: "x", CronExpr: "not a cron", Recurring: true,
	}); !errors.Is(err, automation.ErrInvalidSchedule) {
		t.Errorf("invalid update err = %v, want ErrInvalidSchedule", err)
	}
	if err := service.Delete(ctx, created.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := service.Get(ctx, created.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("Get after delete = %v, want ErrNotFound", err)
	}

	// The server keeps at most 20 tasks.
	for i := 0; i < state.MaxAutomations; i++ {
		if _, err := service.Create(ctx, automation.CreateInput{
			WorkspaceID: workspaceID, Title: "Task", Prompt: "Prompt",
			CronExpr: "0 9 * * *", Recurring: true,
		}); err != nil {
			t.Fatalf("Create %d: %v", i, err)
		}
	}
	if _, err := service.Create(ctx, automation.CreateInput{
		WorkspaceID: workspaceID, Title: "Over", Prompt: "Prompt",
		CronExpr: "0 9 * * *", Recurring: true,
	}); !errors.Is(err, state.ErrAutomationLimit) {
		t.Errorf("over-limit create err = %v, want ErrAutomationLimit", err)
	}
}

func TestServiceScheduledTickDispatchesAndAdvances(t *testing.T) {
	t.Parallel()
	service, store, dispatcher, clk, workspaceID := newServiceHarness(t)
	ctx := context.Background()
	created, err := service.Create(ctx, automation.CreateInput{
		WorkspaceID: workspaceID, Title: "Hourly", Prompt: "Ping",
		CronExpr: "0 * * * *", Recurring: true, Model: "anthropic/claude-test",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Nothing due yet.
	service.Tick(ctx)
	if dispatcher.callCount() != 0 {
		t.Fatalf("dispatched before due: %d", dispatcher.callCount())
	}
	clk.Advance(time.Hour)
	service.Tick(ctx)
	if dispatcher.callCount() != 1 {
		t.Fatalf("dispatched %d times, want 1", dispatcher.callCount())
	}
	after, err := service.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if after.RunCount != 1 || after.LastRunAt == nil || after.DispatchStatus != state.AutomationDispatchDispatched {
		t.Errorf("after run = %+v", after)
	}
	if after.NextRunAt == nil || *after.NextRunAt <= clk.Now().UnixMilli() {
		t.Errorf("next run not advanced: %+v", after.NextRunAt)
	}
	runs, err := service.ListRuns(ctx, created.ID)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 1 || runs[0].DispatchStatus != state.AutomationDispatchDispatched || runs[0].SessionID == nil {
		t.Fatalf("runs = %+v", runs)
	}
	sessionID := *runs[0].SessionID
	// A completed execution reconciles the run's outcome.
	started, _ := json.Marshal(protocol.ExecutionStartedData{Model: "anthropic/claude-test"})
	succeeded, _ := json.Marshal(protocol.ExecutionSucceededData{})
	if _, err := store.Append(ctx, sessionID, protocol.EventExecutionStarted, protocol.EventVersion1, started); err != nil {
		t.Fatalf("append started: %v", err)
	}
	if _, err := store.Append(ctx, sessionID, protocol.EventExecutionSucceeded, protocol.EventVersion1, succeeded); err != nil {
		t.Fatalf("append succeeded: %v", err)
	}
	runs, _ = service.ListRuns(ctx, created.ID)
	if len(runs) != 1 || runs[0].Outcome != state.AutomationRunOutcomeSucceeded {
		t.Errorf("reconciled outcome = %+v", runs)
	}
	// The second tick does not double-dispatch the same occurrence.
	service.Tick(ctx)
	if dispatcher.callCount() != 1 {
		t.Errorf("second tick dispatched again: %d", dispatcher.callCount())
	}
}

func TestServiceRunNowIsIndependentAndSingleFlight(t *testing.T) {
	t.Parallel()
	service, store, dispatcher, _, workspaceID := newServiceHarness(t)
	ctx := context.Background()
	created, err := service.Create(ctx, automation.CreateInput{
		WorkspaceID: workspaceID, Title: "Manual", Prompt: "Run",
		CronExpr: "0 9 * * *", Recurring: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	first, err := service.RunNow(ctx, created.ID)
	if err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	if first.Status != "queued" || first.Run == nil {
		t.Fatalf("first run = %+v", first)
	}
	after, _ := service.Get(ctx, created.ID)
	if after.RunCount != created.RunCount || after.LifecycleStatus != created.LifecycleStatus ||
		after.Enabled != created.Enabled || !int64Equal(after.NextRunAt, created.NextRunAt) {
		t.Errorf("manual run changed the schedule: before=%+v after=%+v", created, after)
	}
	second, err := service.RunNow(ctx, created.ID)
	if err != nil {
		t.Fatalf("second RunNow: %v", err)
	}
	if second.Status != "duplicate" {
		t.Errorf("second status = %q, want duplicate", second.Status)
	}
	// Finish the run's execution, then another manual run is allowed.
	sessionID := *first.Run.SessionID
	started, _ := json.Marshal(protocol.ExecutionStartedData{Model: "fake"})
	succeeded, _ := json.Marshal(protocol.ExecutionSucceededData{})
	_, _ = store.Append(ctx, sessionID, protocol.EventExecutionStarted, protocol.EventVersion1, started)
	_, _ = store.Append(ctx, sessionID, protocol.EventExecutionSucceeded, protocol.EventVersion1, succeeded)
	runs, _ := service.ListRuns(ctx, created.ID)
	if len(runs) != 1 || runs[0].Outcome != state.AutomationRunOutcomeSucceeded {
		t.Fatalf("manual run outcome = %+v", runs)
	}
	third, err := service.RunNow(ctx, created.ID)
	if err != nil || third.Status != "queued" {
		t.Errorf("third run = %+v, %v", third, err)
	}
	if dispatcher.callCount() != 2 {
		t.Errorf("dispatches = %d, want 2", dispatcher.callCount())
	}
}

func TestServiceToggleRestartAndFailure(t *testing.T) {
	t.Parallel()
	service, _, dispatcher, clk, workspaceID := newServiceHarness(t)
	ctx := context.Background()
	created, err := service.Create(ctx, automation.CreateInput{
		WorkspaceID: workspaceID, Title: "Toggle", Prompt: "Run",
		CronExpr: "0 * * * *", Recurring: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	paused, err := service.SetEnabled(ctx, created.ID, false)
	if err != nil {
		t.Fatalf("pause: %v", err)
	}
	if paused.LifecycleStatus != state.AutomationPaused || paused.Enabled || paused.NextRunAt != nil {
		t.Errorf("paused = %+v", paused)
	}
	resumed, err := service.SetEnabled(ctx, created.ID, true)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if resumed.LifecycleStatus != state.AutomationActive || !resumed.Enabled || resumed.NextRunAt == nil {
		t.Errorf("resumed = %+v", resumed)
	}
	if _, err := service.Restart(ctx, created.ID); !errors.Is(err, automation.ErrInvalidState) {
		t.Errorf("restart active err = %v, want ErrInvalidState", err)
	}

	// A failing dispatch retries, then reaches the failed terminal state.
	dispatcher.setFail(true)
	clk.Advance(time.Hour)
	service.Tick(ctx)
	service.Tick(ctx) // retryAt is in the future: no second call yet
	if dispatcher.callCount() != 1 {
		t.Fatalf("retry happened before its delay: %d", dispatcher.callCount())
	}
	failed, _ := service.Get(ctx, created.ID)
	if failed.DispatchStatus != state.AutomationDispatchFailedToDispatch || failed.LastError == "" ||
		failed.RetryAt == nil || failed.LifecycleStatus != state.AutomationActive {
		t.Fatalf("after first failure = %+v", failed)
	}
	clk.Advance(time.Hour)
	service.Tick(ctx)
	failed, _ = service.Get(ctx, created.ID)
	if failed.LifecycleStatus != state.AutomationFailed || failed.Enabled || failed.NextRunAt != nil {
		t.Fatalf("after exhausting retries = %+v", failed)
	}
	if _, err := service.SetEnabled(ctx, created.ID, false); !errors.Is(err, automation.ErrInvalidState) {
		t.Errorf("toggle failed task err = %v, want ErrInvalidState", err)
	}
	dispatcher.setFail(false)
	restarted, err := service.Restart(ctx, created.ID)
	if err != nil {
		t.Fatalf("restart failed: %v", err)
	}
	if restarted.LifecycleStatus != state.AutomationActive || !restarted.Enabled ||
		restarted.NextRunAt == nil || restarted.LastError != "" {
		t.Errorf("restarted = %+v", restarted)
	}
}

func TestServiceFiniteTaskCompletes(t *testing.T) {
	t.Parallel()
	service, _, _, clk, workspaceID := newServiceHarness(t)
	ctx := context.Background()
	oneShot, err := service.Create(ctx, automation.CreateInput{
		WorkspaceID: workspaceID, Title: "Once", Prompt: "Run",
		CronExpr: "0 * * * *", Recurring: false,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	clk.Advance(time.Hour)
	service.Tick(ctx)
	after, _ := service.Get(ctx, oneShot.ID)
	if after.LifecycleStatus != state.AutomationCompleted || after.Enabled || after.NextRunAt != nil || after.RunCount != 1 {
		t.Errorf("one-shot after run = %+v", after)
	}
	if _, err := service.SetEnabled(ctx, oneShot.ID, true); !errors.Is(err, automation.ErrInvalidState) {
		t.Errorf("toggle completed err = %v, want ErrInvalidState", err)
	}
}

func int64Equal(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
