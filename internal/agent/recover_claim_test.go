package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func discardAgentLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func assertInboxRowConsumedOnce(t *testing.T, store *state.Store, sessionID, itemID string) {
	t.Helper()
	ctx := context.Background()
	got, err := store.GetInboxItem(ctx, itemID)
	if err != nil || got.State != protocol.InboxStateConsumed {
		t.Fatalf("GetInboxItem(%s) = %+v, %v; want consumed", itemID, got, err)
	}
	var rows int
	if err := store.Read.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM inbox_items WHERE session_id = ?`, sessionID,
	).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("inbox_items rows for %s = %d, %v; want 1 (no duplicate item)", sessionID, rows, err)
	}
	open, err := store.ListInbox(ctx, sessionID)
	if err != nil || len(open) != 0 {
		t.Fatalf("open inbox after consumption = %+v, %v; want empty", open, err)
	}
}

func countEventType(events []state.Event, typ string) int {
	n := 0
	for _, e := range events {
		if e.Type == typ {
			n++
		}
	}
	return n
}

func readAllSessionEvents(t *testing.T, store *state.Store, sessionID string) []state.Event {
	t.Helper()
	events, err := store.ReadEvents(context.Background(), sessionID, 0, 1<<62, 10000)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	return events
}

func waitClaimReleased(t *testing.T, store *state.Store, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := store.ExecutionClaim(context.Background(), sessionID); errors.Is(err, state.ErrNotFound) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for execution claim release on %s", sessionID)
}

func waitNewTerminalExecution(t *testing.T, store *state.Store, sessionID, notID string) *state.Execution {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		latest, err := store.LatestExecution(ctx, sessionID)
		if err == nil && latest.ID != notID && latest.Status != protocol.ExecutionStatusRunning {
			return latest
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for a new terminal execution in %s (after %s)", sessionID, notID)
	return nil
}

func seedClaimedOpenTurn(t *testing.T, store *state.Store, session *state.Session, text string) (*state.InboxItem, string) {
	t.Helper()
	ctx := context.Background()
	_, item, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: text, Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	started, err := store.AppendClaimedBatch(ctx, session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: "pending"}),
	)
	if err != nil {
		t.Fatalf("AppendClaimedBatch: %v", err)
	}
	return item, started[0].ID
}

// A crash leaves a claim plus open facts; after store reopen Recover closes the
// old facts without releasing the claim, and ResumeSuspended starts one fresh
// execution that sees prior work and the durable restart prompt, consumes the
// existing inbox item once, and releases the claim on completion.
func TestRecoverResumesClaimedTurnWithPromptAndPriorWork(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	dir := store.Dir

	_, item, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "fix the parser", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	step1Msg := protocol.NewID(protocol.PrefixMessage)
	step2Msg := protocol.NewID(protocol.PrefixMessage)
	canaryPath := filepath.Join(t.TempDir(), "must-not-be-written.txt")
	writeInput, err := json.Marshal(map[string]string{"path": canaryPath})
	if err != nil {
		t.Fatalf("encode write input: %v", err)
	}
	if _, err := store.AppendClaimedBatch(ctx, session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: "old"}),
		eventInput(t, protocol.EventStepStarted, &protocol.StepStartedData{Step: 1, MessageID: step1Msg}),
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: step1Msg, Step: 1}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{MessageID: step1Msg, Text: "I will inspect parser.go"}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: "call_done", Tool: "read", Input: json.RawMessage(`{"path":"parser.go"}`), MessageID: step1Msg,
		}),
		eventInput(t, protocol.EventToolSuccess, &protocol.ToolSuccessData{
			ToolCallID: "call_done", Tool: "read",
			Content: []protocol.ToolContentPart{{Type: "text", Text: "prior parser source contents"}},
		}),
		eventInput(t, protocol.EventStepStarted, &protocol.StepStartedData{Step: 2, MessageID: step2Msg}),
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: step2Msg, Step: 2}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: "call_open", Tool: "write", Input: json.RawMessage(writeInput), MessageID: step2Msg,
		}),
	); err != nil {
		t.Fatalf("seed AppendClaimedBatch: %v", err)
	}
	oldExec, err := store.LatestExecution(ctx, session.ID)
	if err != nil {
		t.Fatalf("LatestExecution before crash: %v", err)
	}
	oldExecID := oldExec.ID
	if err := store.Close(); err != nil {
		t.Fatalf("Close crashed store: %v", err)
	}

	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open after crash: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	reconciled, err := agent.Recover(ctx, reopened, discardAgentLogger())
	if err != nil || !reconciled {
		t.Fatalf("Recover = %v, %v; want reconciled true", reconciled, err)
	}
	if _, err := reopened.ExecutionClaim(ctx, session.ID); err != nil {
		t.Fatalf("claim after Recover = %v; claim must survive old execution's server_restarted terminal", err)
	}
	if open, err := reopened.OpenExecutions(ctx); err != nil || len(open) != 0 {
		t.Fatalf("OpenExecutions after Recover = %+v, %v", open, err)
	}
	if open, err := reopened.OpenToolCalls(ctx, session.ID); err != nil || len(open) != 0 {
		t.Fatalf("OpenToolCalls after Recover = %+v, %v", open, err)
	}

	models := fake.New(fake.Step{Deltas: []string{"continued without repeating completed work"}})
	runtime := agent.New(reopened, agent.Options{Provider: models, Logger: discardAgentLogger()})
	runtime.Start(ctx)
	defer func() { _ = runtime.Shutdown(context.Background()) }()

	if err := runtime.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended: %v", err)
	}
	// Concurrent ordinary wake must coalesce, never start a second actor.
	runtime.Wake(ctx, session.ID, session.WorkspaceID)

	finished := waitNewTerminalExecution(t, reopened, session.ID, oldExecID)
	if finished.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("resumed execution = %+v, want succeeded", finished)
	}
	waitClaimReleased(t, reopened, session.ID)

	if models.Calls() != 1 {
		t.Fatalf("provider calls = %d, want exactly 1 resumed model turn", models.Calls())
	}
	request := models.Requests()[0]
	userPrompts, restartPrompts, priorAssistants, priorToolResults, failedToolResults := 0, 0, 0, 0, 0
	lastUserText := ""
	for _, msg := range request.Messages {
		if msg.Role == provider.RoleUser {
			lastUserText = msg.Text
		}
		switch msg.Text {
		case "fix the parser":
			userPrompts++
		case agent.ContinueAfterServerRestart:
			restartPrompts++
		case "I will inspect parser.go":
			priorAssistants++
		case "prior parser source contents":
			priorToolResults++
		case "The server restarted before the tool call finished.":
			failedToolResults++
		}
	}
	if userPrompts != 1 || restartPrompts != 1 || priorAssistants != 1 || priorToolResults != 1 || failedToolResults != 1 {
		t.Fatalf("request messages counts prompt=%d restart=%d priorAssistant=%d priorTool=%d failedTool=%d; messages=%+v",
			userPrompts, restartPrompts, priorAssistants, priorToolResults, failedToolResults, request.Messages)
	}
	if lastUserText != agent.ContinueAfterServerRestart {
		t.Fatalf("last user message in resumed request = %q, want restart continuation prompt", lastUserText)
	}

	assertInboxRowConsumedOnce(t, reopened, session.ID, item.ID)
	exchanges, err := reopened.ToolExchanges(ctx, session.ID)
	if err != nil || len(exchanges) != 2 {
		t.Fatalf("tool exchanges = %+v, %v; want the two historical calls and no re-run", exchanges, err)
	}
	if _, err := os.Stat(canaryPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("open write tool call ran after restart (canary exists, stat err=%v)", err)
	}
	messages, err := reopened.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	for _, m := range messages {
		if m.Text == "fix the parser" && m.Role == protocol.MessageRoleUser && m.Status != protocol.MessageStatusComplete {
			t.Errorf("user message status = %s, want complete", m.Status)
		}
	}

	events := readAllSessionEvents(t, reopened, session.ID)
	if n := countEventType(events, protocol.EventExecutionStarted); n != 2 {
		t.Errorf("execution.started events = %d, want 2 (old + resumed)", n)
	}
	terminals := countEventType(events, protocol.EventExecutionSucceeded) +
		countEventType(events, protocol.EventExecutionFailed) +
		countEventType(events, protocol.EventExecutionInterrupted)
	if terminals != 2 {
		t.Errorf("execution terminal events = %d, want exactly 2 (one per execution)", terminals)
	}
	if n := countEventType(events, protocol.EventInboxEnqueued); n != 1 {
		t.Errorf("inbox.enqueued events = %d, want 1 (item never re-enqueued)", n)
	}
	restartNoticeEvents := 0
	for _, e := range events {
		if e.Type != protocol.EventMessageCreated {
			continue
		}
		var data protocol.MessageCreatedData
		if err := json.Unmarshal(e.Data, &data); err != nil {
			t.Fatalf("decode message.created: %v", err)
		}
		if data.Notice == protocol.MessageNoticeRestart {
			restartNoticeEvents++
			if data.Text != agent.ContinueAfterServerRestart || data.Role != protocol.MessageRoleUser || data.Source != "" {
				t.Errorf("restart notice message = %+v", data)
			}
		}
	}
	if restartNoticeEvents != 1 {
		t.Errorf("durable restart notice message.created count = %d, want 1", restartNoticeEvents)
	}
}

// Child claims are released by Recover (no durable background subagent jobs in
// #4); only the root claim resumes.
func TestRecoverReleasesOrphanChildClaimsOnly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, root := openStore(t)
	child, err := store.CreateChildSession(ctx, root.ID, "child task", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	_, childItem, err := store.AdmitPrompt(ctx, child.ID,
		state.Prompt{Text: "child subtask prompt", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt child: %v", err)
	}
	if _, err := store.AppendClaimedBatch(ctx, child.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: childItem.ID, ExecutionID: "c"}),
	); err != nil {
		t.Fatalf("AppendClaimedBatch child: %v", err)
	}
	_, rootOldExec := seedClaimedOpenTurn(t, store, root, "root work prompt")
	if _, err := agent.Recover(ctx, store, discardAgentLogger()); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	models := fake.New(fake.Step{Deltas: []string{"root resumed"}})
	runtime := agent.New(store, agent.Options{Provider: models, Logger: discardAgentLogger()})
	runtime.Start(ctx)
	defer func() { _ = runtime.Shutdown(context.Background()) }()
	if err := runtime.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended: %v", err)
	}

	latest := waitNewTerminalExecution(t, store, root.ID, rootOldExec)
	if latest.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("root execution = %+v, want succeeded", latest)
	}
	waitClaimReleased(t, store, root.ID)
	if _, err := store.ExecutionClaim(ctx, child.ID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("child claim after Recover = %v, want released", err)
	}
	time.Sleep(100 * time.Millisecond)
	if models.Calls() != 1 {
		t.Fatalf("provider calls = %d, want 1 (only root resumed)", models.Calls())
	}
	childMessages, err := store.ListMessages(ctx, child.ID)
	if err != nil {
		t.Fatalf("ListMessages child: %v", err)
	}
	for _, m := range childMessages {
		if m.Text == agent.ContinueAfterServerRestart {
			t.Fatal("orphan child session received a restart resume prompt")
		}
	}
}

// Success, failure, and user stop release the claim atomically with their
// terminal; a user stop is never auto-resumed by a later restart.
func TestRuntimeClaimReleaseOnSuccessFailureAndUserStop(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	models := fake.New(
		fake.Step{Deltas: []string{"first ok"}},
		fake.Step{Err: &provider.Error{Code: provider.CodeServerError, Message: "boom"}},
	)
	runtime := agent.New(store, agent.Options{
		Provider: models, Logger: discardAgentLogger(), MaxRetries: -1,
	})
	runtime.Start(ctx)

	promptSession(t, store, runtime, session, "turn one")
	first := waitTerminalExecution(t, store, session.ID)
	if first.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("first execution = %+v, want succeeded", first)
	}
	waitClaimReleased(t, store, session.ID)

	// A new turn starts from counter 0 and its failure also releases the claim.
	promptSession(t, store, runtime, session, "turn two fails")
	second := waitNewTerminalExecution(t, store, session.ID, first.ID)
	if second.Status != protocol.ExecutionStatusFailed {
		t.Fatalf("second execution = %+v, want failed", second)
	}
	waitClaimReleased(t, store, session.ID)
	if err := runtime.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func TestClaimSurvivesGracefulShutdownAndUserStopDoesNot(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	blocking := fake.New(fake.Step{
		Deltas: []string{"partial work"},
		Hold:   func(ctx context.Context) { <-ctx.Done() },
	})
	r1 := agent.New(store, agent.Options{Provider: blocking, Logger: discardAgentLogger()})
	r1.Start(ctx)
	_, item, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "long task", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	r1.Wake(ctx, session.ID, workspace.ID)
	deadline := time.Now().Add(5 * time.Second)
	for blocking.Calls() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if blocking.Calls() == 0 {
		t.Fatal("provider never started")
	}
	// Graceful shutdown closes the open execution with shutdown and keeps claim.
	if err := r1.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	exec, err := store.LatestExecution(ctx, session.ID)
	if err != nil || exec.Status != protocol.ExecutionStatusInterrupted || exec.Reason != protocol.InterruptReasonShutdown {
		t.Fatalf("shutdown execution = %+v, %v; want interrupted/shutdown", exec, err)
	}
	if _, err := store.ExecutionClaim(ctx, session.ID); err != nil {
		t.Fatalf("claim after graceful shutdown = %v, want kept", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close store: %v", err)
	}

	// Restart after shutdown: claim resumes and completes, consuming item once.
	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen after shutdown: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	if _, err := agent.Recover(ctx, reopened, discardAgentLogger()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	answer := fake.New(fake.Step{Deltas: []string{"finished after shutdown restart"}})
	r2 := agent.New(reopened, agent.Options{Provider: answer, Logger: discardAgentLogger()})
	r2.Start(ctx)
	defer func() { _ = r2.Shutdown(context.Background()) }()
	if err := r2.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended: %v", err)
	}
	done := waitNewTerminalExecution(t, reopened, session.ID, exec.ID)
	if done.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("resumed after shutdown = %+v, want succeeded", done)
	}
	waitClaimReleased(t, reopened, session.ID)
	assertInboxRowConsumedOnce(t, reopened, session.ID, item.ID)
	if answer.Calls() != 1 {
		t.Fatalf("answer provider calls = %d, want 1", answer.Calls())
	}
	if err := r2.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown r2 before user-stop runtime: %v", err)
	}

	// User stop on a fresh turn releases claim and prevents future auto-resume.
	stoppedModel := fake.New(fake.Step{Hold: func(ctx context.Context) { <-ctx.Done() }})
	r3 := agent.New(reopened, agent.Options{Provider: stoppedModel, Logger: discardAgentLogger()})
	r3.Start(ctx)
	promptSession(t, reopened, r3, session, "stop me deliberately")
	stopDeadline := time.Now().Add(15 * time.Second)
	for stoppedModel.Calls() == 0 && time.Now().Before(stopDeadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if stoppedModel.Calls() == 0 {
		latest, lerr := store.LatestExecution(context.Background(), session.ID)
		t.Fatalf("stop model never started after 15s (latest exec=%+v err=%v, inboxPaused=%v)", latest, lerr, reopened.InboxPaused(context.Background(), session.ID))
	}
	if !r3.Interrupt(session.ID) {
		t.Fatal("Interrupt reported no open execution")
	}
	stopped := waitNewTerminalExecution(t, reopened, session.ID, done.ID)
	if stopped.Status != protocol.ExecutionStatusInterrupted || stopped.Reason != protocol.InterruptReasonUser {
		t.Fatalf("stopped execution = %+v, want interrupted/user", stopped)
	}
	waitClaimReleased(t, reopened, session.ID)
	if err := r3.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown r3: %v", err)
	}
	_ = reopened.Close()

	third, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen after user stop: %v", err)
	}
	defer func() { _ = third.Close() }()
	if _, err := agent.Recover(ctx, third, discardAgentLogger()); err != nil {
		t.Fatalf("Recover third: %v", err)
	}
	freshModel := fake.New(fake.Step{Deltas: []string{"should not run"}})
	r4 := agent.New(third, agent.Options{Provider: freshModel, Logger: discardAgentLogger()})
	r4.Start(ctx)
	defer func() { _ = r4.Shutdown(context.Background()) }()
	if err := r4.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended third: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if freshModel.Calls() != 0 {
		t.Fatalf("provider called %d times after user stop; want 0", freshModel.Calls())
	}
}

// providerHook runs a callback on Stream entry before delegating to a wrapped
// provider. It lets tests inspect durable claim state at the exact moment the
// model turn begins.
type providerHook struct {
	inner provider.Provider
	enter func()
}

func (p *providerHook) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	p.enter()
	return p.inner.Stream(ctx, req)
}

// Resume counter increments durably BEFORE a resume turn runs and survives
// store reopen cycles. With default maxAttempts=10, attempts 1..10 resume and
// the 11th attempt writes execution.failed(resume_exhausted) and releases the
// claim without calling the model.
func TestResumeCounterPersistsAcrossReopensAndFailsEleventhAttempt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session10, err := store.CreateSession(ctx, workspace.ID, "tenth")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	session11, err := store.CreateSession(ctx, workspace.ID, "eleventh")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	_, old10 := seedClaimedOpenTurn(t, store, session10, "keep going ten")
	_, old11 := seedClaimedOpenTurn(t, store, session11, "should fail on eleven")

	// Advance session10's counter to 9 across nine separate store close/reopen
	// cycles so cross-restart durability is exercised for real.
	for i := 1; i <= 9; i++ {
		attempts, err := store.CountExecutionResume(ctx, session10.ID)
		if err != nil || attempts != int64(i) {
			t.Fatalf("CountExecutionResume %d = %d, %v", i, attempts, err)
		}
		if err := store.Close(); err != nil {
			t.Fatalf("Close cycle %d: %v", i, err)
		}
		store, err = state.Open(ctx, dir)
		if err != nil {
			t.Fatalf("Open cycle %d: %v", i, err)
		}
	}
	// Advance session11 to 10 prior resume attempts on this same store.
	for i := 1; i <= 10; i++ {
		attempts, err := store.CountExecutionResume(ctx, session11.ID)
		if err != nil || attempts != int64(i) {
			t.Fatalf("session11 CountExecutionResume %d = %d, %v", i, attempts, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close before attempt 10/11: %v", err)
	}

	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open before attempt 10/11: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	claim10, err := reopened.ExecutionClaim(ctx, session10.ID)
	if err != nil || claim10.ResumeAttempts != 9 {
		t.Fatalf("session10 persisted attempts = %+v, %v; want 9", claim10, err)
	}
	claim11, err := reopened.ExecutionClaim(ctx, session11.ID)
	if err != nil || claim11.ResumeAttempts != 10 {
		t.Fatalf("session11 persisted attempts = %+v, %v; want 10", claim11, err)
	}

	// First run session10's 10th resume (attempts=10 <= maxAttempts=10).
	if _, err := agent.Recover(ctx, reopened, discardAgentLogger()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	// Release session11 from auto-resume in this pass by pausing its queue so
	// only session10 resumes now.
	if err := reopened.PauseInbox(ctx, session11.ID, protocol.InboxPauseManual); err != nil {
		t.Fatalf("PauseInbox session11: %v", err)
	}
	var mu sync.Mutex
	observedAttempts := int64(-1)
	inner := fake.New(fake.Step{Deltas: []string{"tenth succeeded"}})
	hooked := &providerHook{inner: inner, enter: func() {
		mu.Lock()
		defer mu.Unlock()
		claim, err := reopened.ExecutionClaim(context.Background(), session10.ID)
		if err == nil {
			observedAttempts = claim.ResumeAttempts
		}
	}}
	r := agent.New(reopened, agent.Options{Provider: hooked, Logger: discardAgentLogger()})
	r.Start(ctx)
	defer func() { _ = r.Shutdown(context.Background()) }()
	if err := r.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended tenth: %v", err)
	}
	done10 := waitNewTerminalExecution(t, reopened, session10.ID, old10)
	if done10.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("tenth resume execution = %+v, want succeeded", done10)
	}
	mu.Lock()
	gotAttempts := observedAttempts
	mu.Unlock()
	if gotAttempts != 10 {
		t.Fatalf("durable ResumeAttempts observed inside model Stream = %d, want 10", gotAttempts)
	}
	waitClaimReleased(t, reopened, session10.ID)

	// Now session11 (attempts already 10, so next increment is 11 > 10) must
	// fail with resume_exhausted and release its claim without a model call.
	if err := r.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown tenth runtime: %v", err)
	}
	if err := reopened.ResumeInbox(ctx, session11.ID); err != nil {
		t.Fatalf("ResumeInbox session11: %v", err)
	}
	models11 := fake.New(fake.Step{Deltas: []string{"must never run"}})
	r11 := agent.New(reopened, agent.Options{Provider: models11, Logger: discardAgentLogger()})
	r11.Start(ctx)
	defer func() { _ = r11.Shutdown(context.Background()) }()
	if err := r11.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended eleventh: %v", err)
	}
	done11 := waitNewTerminalExecution(t, reopened, session11.ID, old11)
	if done11.Status != protocol.ExecutionStatusFailed ||
		done11.Code != agent.ResumeExhaustedCode || done11.Message != agent.ResumeExhaustedMessage {
		t.Fatalf("eleventh resume execution = %+v, want failed %s / %s",
			done11, agent.ResumeExhaustedCode, agent.ResumeExhaustedMessage)
	}
	waitClaimReleased(t, reopened, session11.ID)
	if models11.Calls() != 0 {
		t.Fatalf("eleventh resume called the model %d times, want 0", models11.Calls())
	}
	stored11, err := reopened.GetSession(ctx, session11.ID)
	if err != nil || stored11.Status != state.StatusFailed {
		t.Fatalf("session11 status = %+v, %v; want failed", stored11, err)
	}
	msgs11, err := reopened.ListMessages(ctx, session11.ID)
	if err != nil {
		t.Fatalf("ListMessages session11: %v", err)
	}
	for _, m := range msgs11 {
		if m.Text == agent.ContinueAfterServerRestart {
			t.Fatal("exhausted claim received a restart prompt message")
		}
	}
}

// A claim with no remaining pending inbox item (its item was consumed right
// before process death) still resumes via one direct continuation turn; a
// durable-paused queue keeps its claim and counter until the queue resumes.
func TestResumeSuspendedNoPendingItemAndPausedQueue(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	_, item, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "already consumed before crash", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	started, err := store.AppendClaimedBatch(ctx, session.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: "old"}),
		eventInput(t, protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: item.ID}),
	)
	if err != nil {
		t.Fatalf("AppendClaimedBatch: %v", err)
	}
	oldID := started[0].ID

	session2, err := store.CreateSession(ctx, session.WorkspaceID, "paused")
	if err != nil {
		t.Fatalf("CreateSession paused: %v", err)
	}
	item2, oldID2 := seedClaimedOpenTurn(t, store, session2, "paused queued prompt")
	if err := store.PauseInbox(ctx, session2.ID, protocol.InboxPauseManual); err != nil {
		t.Fatalf("PauseInbox: %v", err)
	}

	if _, err := agent.Recover(ctx, store, discardAgentLogger()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	models := fake.New(fake.Step{Deltas: []string{"continuation without inbox item"}})
	runtime := agent.New(store, agent.Options{Provider: models, Logger: discardAgentLogger()})
	runtime.Start(ctx)
	defer func() { _ = runtime.Shutdown(context.Background()) }()
	if err := runtime.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended: %v", err)
	}

	done := waitNewTerminalExecution(t, store, session.ID, oldID)
	if done.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("no-item continuation execution = %+v, want succeeded", done)
	}
	waitClaimReleased(t, store, session.ID)
	claim2, err := store.ExecutionClaim(ctx, session2.ID)
	if err != nil || claim2.ResumeAttempts != 0 {
		t.Fatalf("paused claim after sweep = %+v, %v; want kept with ResumeAttempts 0", claim2, err)
	}
	time.Sleep(150 * time.Millisecond)
	if models.Calls() != 1 {
		t.Fatalf("provider calls while queue paused = %d, want 1 (paused session never ran)", models.Calls())
	}
	assertInboxRowConsumedOnce(t, store, session.ID, item.ID)

	if err := store.ResumeInbox(ctx, session2.ID); err != nil {
		t.Fatalf("ResumeInbox: %v", err)
	}
	runtime.Wake(ctx, session2.ID, session2.WorkspaceID)
	done2 := waitNewTerminalExecution(t, store, session2.ID, oldID2)
	if done2.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("resumed paused session execution = %+v, want succeeded", done2)
	}
	waitClaimReleased(t, store, session2.ID)
	if models.Calls() != 2 {
		t.Fatalf("provider calls after queue resume = %d, want 2", models.Calls())
	}
	assertInboxRowConsumedOnce(t, store, session2.ID, item2.ID)
}

// Recovery and resume sweeps refuse a store that does not hold the exclusive
// single-instance state lock.
func TestRecoveryRequiresExclusiveStateLock(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, _ := openStore(t)
	if !store.HasExclusiveLock() {
		t.Fatal("fresh state.Open store does not report holding its exclusive lock")
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := agent.Recover(ctx, store, nil); !errors.Is(err, state.ErrLocked) {
		t.Fatalf("Recover on closed store error = %v, want ErrLocked", err)
	}
	runtime := agent.New(store, agent.Options{Logger: discardAgentLogger()})
	if err := runtime.ResumeSuspended(ctx); !errors.Is(err, state.ErrLocked) {
		t.Fatalf("ResumeSuspended on closed store error = %v, want ErrLocked", err)
	}
}
