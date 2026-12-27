package automation_test

import (
	"context"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/automation"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// recvAutomationChange waits up to 3s for an automations.changed event.
func recvAutomationChange(t *testing.T, sub *state.Subscription, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		ev, ok := sub.Recv(ctx)
		if !ok {
			t.Fatalf("subscription closed waiting for automations.changed after %s", what)
		}
		if ev.Type == protocol.EventAutomationsChanged {
			return
		}
	}
}

// assertNoAutomationChange asserts no automations.changed within 150ms.
func assertNoAutomationChange(t *testing.T, sub *state.Subscription, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	for {
		ev, ok := sub.Recv(ctx)
		if !ok {
			return
		}
		if ev.Type == protocol.EventAutomationsChanged {
			t.Fatalf("unexpected automations.changed after %s: %s", what, string(ev.Data))
		}
	}
}

// TestAutomationMutationsPublishAndReadsAndIdleTicksDoNot proves clients get
// a push when tasks/runs actually change, while list reads and idle scheduler
// ticks never emit — closing off any client-refetch -> read -> event -> refetch
// feedback loop.
func TestAutomationMutationsPublishAndReadsAndIdleTicksDoNot(t *testing.T) {
	t.Parallel()

	svc, store, _, clk, workspaceID := newServiceHarness(t)
	sub := store.SubscribeAll()
	defer sub.Close()
	ctx := context.Background()

	task, err := svc.Create(ctx, automation.CreateInput{
		WorkspaceID: workspaceID,
		Title:       "Nightly summary",
		Prompt:      "Summarize progress",
		CronExpr:    "0 9 * * *",
		Recurring:   true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	recvAutomationChange(t, sub, "create")

	// List reconciles and reads; idle Tick (task not due) writes nothing.
	if _, err := svc.List(ctx); err != nil {
		t.Fatalf("List: %v", err)
	}
	svc.Tick(ctx)
	assertNoAutomationChange(t, sub, "idle List and Tick after create")

	if _, err := svc.SetEnabled(ctx, task.ID, false); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}
	recvAutomationChange(t, sub, "disable")

	if err := svc.Delete(ctx, task.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	recvAutomationChange(t, sub, "delete")

	// A due scheduled run emits on the busy tick; afterwards an idle tick
	// and an idle list read at the same clock emit nothing.
	clk.Advance(26 * time.Hour)
	if _, err := svc.Create(ctx, automation.CreateInput{
		WorkspaceID: workspaceID,
		Title:       "Frequent",
		Prompt:      "Ping",
		CronExpr:    "* * * * *",
		Recurring:   true,
	}); err != nil {
		t.Fatalf("Create second: %v", err)
	}
	recvAutomationChange(t, sub, "create second")
	clk.Advance(2 * time.Minute)
	svc.Tick(ctx) // synchronous: all claim/dispatch writes committed on return

	// Drain any reconcile transition a List triggers, then assert quiet.
	if _, err := svc.List(ctx); err != nil {
		t.Fatalf("List: %v", err)
	}
	for {
		ctxDrain, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		ev, ok := sub.Recv(ctxDrain)
		cancel()
		if !ok {
			break
		}
		if ev.Type == protocol.EventAutomationsChanged {
			continue
		}
	}
	svc.Tick(ctx)
	if _, err := svc.List(ctx); err != nil {
		t.Fatalf("List: %v", err)
	}
	assertNoAutomationChange(t, sub, "idle tick and list at fixed clock")
}
