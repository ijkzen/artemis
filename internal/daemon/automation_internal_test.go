package daemon

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// A task bound to a session delivers into that session instead of opening a
// new one, uses a deterministic valid message ID so a redispatch is
// idempotent, pins the task model, and marks the prompt's source with the run.
func TestAutomationDispatcherReusesBoundSessionAndMarksSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	bound, err := store.CreateSession(ctx, workspace.ID, "Original title")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := store.SetSessionModel(ctx, bound.ID, "anthropic/original"); err != nil {
		t.Fatalf("SetSessionModel: %v", err)
	}
	dispatcher := &automationDispatcher{store: store, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	taskID := "aut_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	runID := protocol.AutomationRunID(taskID, 1_730_000_000_000)
	task := state.Automation{
		ID: taskID, WorkspaceID: workspace.ID, TargetSessionID: bound.ID,
		Title: "Bound task", Prompt: "Check in", Model: "anthropic/claude-test",
	}
	run := state.AutomationRun{RunID: runID, AutomationID: taskID, WorkspaceID: workspace.ID}

	sessionID, err := dispatcher.DispatchAutomation(ctx, task, run)
	if err != nil {
		t.Fatalf("DispatchAutomation: %v", err)
	}
	if sessionID != bound.ID {
		t.Fatalf("dispatch session = %q, want the bound session %q", sessionID, bound.ID)
	}
	sessions, _, err := store.ListSessions(ctx, workspace.ID, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Errorf("sessions = %d, want no extra session for a bound task", len(sessions))
	}
	messages, err := store.ListMessages(ctx, bound.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 {
		t.Fatalf("messages = %+v, want one automation prompt", messages)
	}
	message := messages[0]
	if message.Text != "Check in" || message.ID != automationMessageID(runID) {
		t.Errorf("message = %+v, want text and deterministic id %q", message, automationMessageID(runID))
	}
	if !protocol.ValidID(message.ID) {
		t.Errorf("message id %q is not a valid prefixed ID", message.ID)
	}
	if message.Source != protocol.AutomationMessageSourcePrefix+runID {
		t.Errorf("message source = %q, want %q", message.Source, protocol.AutomationMessageSourcePrefix+runID)
	}
	stored, err := store.GetSession(ctx, bound.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Model != "anthropic/original" || stored.Title != "Original title" {
		t.Errorf("bound session = %+v, want the user's untouched model and title", stored)
	}

	// Dispatching the same run again is idempotent at the inbox.
	if _, err := dispatcher.DispatchAutomation(ctx, task, run); err != nil {
		t.Fatalf("second DispatchAutomation: %v", err)
	}
	messages, err = store.ListMessages(ctx, bound.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 {
		t.Errorf("messages after re-dispatch = %d, want idempotent 1", len(messages))
	}

	// An unbound task opens its own session named after the task and pins the
	// task model; retrying the same run resumes that session idempotently.
	unbound := state.Automation{
		ID: taskID, WorkspaceID: workspace.ID, Title: "Fresh task", Prompt: "Run",
		Model: "anthropic/unbound",
	}
	unboundRun := state.AutomationRun{
		RunID:        protocol.ManualAutomationRunID(taskID, "run_0192f3a0-7b1c-7d2e-8f3a-123456789abc"),
		AutomationID: taskID, WorkspaceID: workspace.ID,
	}
	freshID, err := dispatcher.DispatchAutomation(ctx, unbound, unboundRun)
	if err != nil {
		t.Fatalf("unbound DispatchAutomation: %v", err)
	}
	if freshID == bound.ID {
		t.Fatalf("unbound dispatch reused the bound session")
	}
	fresh, err := store.GetSession(ctx, freshID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Title != "Fresh task" || fresh.WorkspaceID != workspace.ID || fresh.Model != "anthropic/unbound" {
		t.Errorf("fresh session = %+v, want title, workspace, and pinned model", fresh)
	}
	freshMessages, err := store.ListMessages(ctx, freshID)
	if err != nil {
		t.Fatal(err)
	}
	if len(freshMessages) != 1 || freshMessages[0].Source != protocol.AutomationMessageSourcePrefix+unboundRun.RunID {
		t.Errorf("fresh session messages = %+v, want the automation source marker", freshMessages)
	}
	// Simulate a dispatcher retry after a crash lost the run's session ID: the
	// deterministic message lookup must reuse the same session and prompt.
	retriedID, err := dispatcher.DispatchAutomation(ctx, unbound, unboundRun)
	if err != nil {
		t.Fatalf("retried unbound DispatchAutomation: %v", err)
	}
	if retriedID != freshID {
		t.Errorf("retried session = %q, want %q", retriedID, freshID)
	}
	sessions, _, err = store.ListSessions(ctx, workspace.ID, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 {
		t.Errorf("sessions after retry = %d, want no duplicate session", len(sessions))
	}
	freshMessages, err = store.ListMessages(ctx, freshID)
	if err != nil {
		t.Fatal(err)
	}
	if len(freshMessages) != 1 {
		t.Errorf("fresh session messages after retry = %d, want 1", len(freshMessages))
	}

	// A bound session that disappeared fails dispatch instead of creating a
	// replacement session behind the user's back.
	missing := task
	missing.TargetSessionID = bound.ID
	if err := store.DeleteSession(ctx, bound.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := dispatcher.DispatchAutomation(ctx, missing, run); err == nil {
		t.Errorf("dispatch to a deleted bound session succeeded, want an error")
	}
}
