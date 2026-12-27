package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func reopenAgentStore(t *testing.T, dir string) *state.Store {
	t.Helper()
	store, err := state.Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("state.Open reopen: %v", err)
	}
	return store
}

func messagesContaining(messages []state.Message, needle string) []state.Message {
	var out []state.Message
	for _, m := range messages {
		if strings.Contains(m.Text, needle) {
			out = append(out, m)
		}
	}
	return out
}

func waitForMessagesContaining(t *testing.T, store *state.Store, sessionID, needle string, want int) []state.Message {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		messages, err := store.ListMessages(context.Background(), sessionID)
		if err == nil {
			found := messagesContaining(messages, needle)
			if len(found) >= want {
				return found
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	messages, _ := store.ListMessages(context.Background(), sessionID)
	t.Fatalf("timed out waiting for %d messages containing %q in %s (have %+v)", want, needle, sessionID, messages)
	return nil
}

func seedClaimedBackgroundChild(t *testing.T, store *state.Store, parent *state.Session, priorAttempts int, markerStatus state.BackgroundStatus) (*state.Session, *state.BackgroundNotification) {
	t.Helper()
	ctx := context.Background()
	child, err := store.CreateChildSession(ctx, parent.ID, "child task", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	_, item, err := store.AdmitPrompt(ctx, child.ID,
		state.Prompt{Text: "subtask prompt", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt child: %v", err)
	}
	if _, err := store.AppendClaimedBatch(ctx, child.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: "c"}),
	); err != nil {
		t.Fatalf("AppendClaimedBatch child: %v", err)
	}
	for i := 0; i < priorAttempts; i++ {
		if _, err := store.CountExecutionResume(ctx, child.ID); err != nil {
			t.Fatalf("CountExecutionResume seed: %v", err)
		}
	}
	var rec *state.BackgroundNotification
	if markerStatus != "" {
		r := state.BackgroundNotification{
			NotificationID: protocol.NewID(protocol.PrefixMessage),
			JobID:          child.ID,
			Kind:           state.BackgroundKindSubagent,
			SessionID:      parent.ID,
			ParentID:       parent.ID,
			ChildID:        child.ID,
			Agent:          child.AgentID,
			Description:    child.Title,
			Status:         markerStatus,
		}
		if err := store.PutBackgroundNotification(ctx, r); err != nil {
			t.Fatalf("PutBackgroundNotification child: %v", err)
		}
		rec = &r
	}
	return child, rec
}

// Shell background markers survive a real store Close/Open. Recovery reports
// a still-running marker as cancelled ("server restarted") and replays
// completed markers from their persisted result with resume:false (no wake of
// an idle session), clears each marker atomically, and never duplicates on a
// further restart.
func TestShellBackgroundRecoveryAtMostOnceAndNoIdleWake(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store1, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	ws, err := store1.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	owner, err := store1.CreateSession(ctx, ws.ID, "owner")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	idle, err := store1.CreateSession(ctx, ws.ID, "idle")
	if err != nil {
		t.Fatalf("CreateSession idle: %v", err)
	}

	runID := protocol.NewID(protocol.PrefixMessage)
	doneID := protocol.NewID(protocol.PrefixMessage)
	errID := protocol.NewID(protocol.PrefixMessage)
	idleID := protocol.NewID(protocol.PrefixMessage)
	seed := []state.BackgroundNotification{
		{NotificationID: runID, JobID: "job_run_bg", Kind: state.BackgroundKindShell, SessionID: owner.ID, Command: "sleep 30", Status: state.BackgroundStatusRunning},
		{NotificationID: doneID, JobID: "job_done_bg", Kind: state.BackgroundKindShell, SessionID: owner.ID, Command: "make check", Status: state.BackgroundStatusCompleted, Output: "all tests passed"},
		{NotificationID: errID, JobID: "job_err_bg", Kind: state.BackgroundKindShell, SessionID: owner.ID, Command: "false", Status: state.BackgroundStatusError, Error: "exited badly"},
		{NotificationID: idleID, JobID: "job_idle_bg", Kind: state.BackgroundKindShell, SessionID: idle.ID, Command: "npm run dev", Status: state.BackgroundStatusRunning},
	}
	for _, rec := range seed {
		if err := store1.PutBackgroundNotification(ctx, rec); err != nil {
			t.Fatalf("Put shell marker: %v", err)
		}
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("Close store1: %v", err)
	}

	for boot := 0; boot < 2; boot++ {
		store := reopenAgentStore(t, dir)
		if _, err := agent.Recover(ctx, store, discardAgentLogger()); err != nil {
			t.Fatalf("Recover: %v", err)
		}
		models := fake.New()
		runtime := agent.New(store, agent.Options{Provider: models, Logger: discardAgentLogger()})
		runtime.Start(ctx)
		if err := runtime.ResumeSuspended(ctx); err != nil {
			t.Fatalf("ResumeSuspended boot %d: %v", boot, err)
		}
		if err := runtime.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown boot %d: %v", boot, err)
		}
		if models.Calls() != 0 {
			t.Fatalf("boot %d provider calls = %d, want 0 (resume:false never wakes idle session)", boot, models.Calls())
		}

		ownerMsgs, err := store.ListMessages(ctx, owner.ID)
		if err != nil {
			t.Fatalf("ListMessages owner: %v", err)
		}
		byID := map[string]state.Message{}
		for _, m := range ownerMsgs {
			if strings.HasPrefix(m.Text, "<shell ") {
				byID[m.ID] = m
			}
		}
		if len(byID) != 3 {
			t.Fatalf("boot %d shell notes = %d (%+v), want 3 unique notifications", boot, len(byID), byID)
		}
		if m, ok := byID[runID]; !ok || !strings.Contains(m.Text, `state="cancelled"`) || !strings.Contains(m.Text, jobs.RestartCancelledShellText) {
			t.Fatalf("boot %d running marker note = %+v, want cancelled server-restarted text", boot, m)
		}
		if m, ok := byID[doneID]; !ok || !strings.Contains(m.Text, `state="completed"`) || !strings.Contains(m.Text, "all tests passed") {
			t.Fatalf("boot %d completed marker note = %+v, want persisted output", boot, m)
		}
		if m, ok := byID[errID]; !ok || !strings.Contains(m.Text, `state="error"`) || !strings.Contains(m.Text, "exited badly") {
			t.Fatalf("boot %d error marker note = %+v, want persisted error", boot, m)
		}
		idleMsgs, err := store.ListMessages(ctx, idle.ID)
		if err != nil || len(messagesContaining(idleMsgs, "<shell ")) != 1 {
			t.Fatalf("boot %d idle shell notes = %d, want 1", boot, len(messagesContaining(idleMsgs, "<shell ")))
		}
		for _, s := range []string{owner.ID, idle.ID} {
			if n := countEventType(readAllSessionEvents(t, store, s), protocol.EventExecutionStarted); n != 0 {
				t.Fatalf("boot %d session %s execution.started = %d, want 0 (resume:false)", boot, s, n)
			}
		}
		pending, err := store.ListBackgroundNotifications(ctx)
		if err != nil || len(pending) != 0 {
			t.Fatalf("boot %d leftover background markers = %+v, %v", boot, pending, err)
		}
		if err := store.Close(); err != nil {
			t.Fatalf("Close boot store: %v", err)
		}
	}
}

// A running background subagent marker keeps its child claim through Recover,
// resumes on the SAME durable claim budget (prior attempts + 1 observed inside
// the resumed turn), and delivers exactly one completion note to the parent
// with the marker cleared — with no repeat on a subsequent restart.
func TestSubagentRunningRecoveryKeepsClaimSharesBudgetAndNotifiesOnce(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store1, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	ws, err := store1.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	parent, err := store1.CreateSession(ctx, ws.ID, "parent")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	child, rec := seedClaimedBackgroundChild(t, store1, parent, 2, state.BackgroundStatusRunning)
	// An unrelated child claim with no background marker is still orphaned and
	// released by Recover.
	orphan, err := store1.CreateChildSession(ctx, parent.ID, "orphan", "")
	if err != nil {
		t.Fatalf("CreateChildSession orphan: %v", err)
	}
	if _, err := store1.AppendClaimedBatch(ctx, orphan.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
	); err != nil {
		t.Fatalf("AppendClaimedBatch orphan: %v", err)
	}
	oldChildExec, err := store1.LatestExecution(ctx, child.ID)
	if err != nil {
		t.Fatalf("LatestExecution before close: %v", err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("Close store1: %v", err)
	}

	store2 := reopenAgentStore(t, dir)
	if _, err := agent.Recover(ctx, store2, discardAgentLogger()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	claim, err := store2.ExecutionClaim(ctx, child.ID)
	if err != nil || claim.ResumeAttempts != 2 {
		t.Fatalf("child claim after Recover = %+v, %v; want kept with ResumeAttempts=2", claim, err)
	}
	if _, err := store2.ExecutionClaim(ctx, orphan.ID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("orphan child claim after Recover = %v, want released", err)
	}

	var seenAttempts atomic.Int64
	models := fake.New(fake.Step{
		Deltas: []string{"recovered child answer"},
		Hold: func(ctx context.Context) {
			if c, err := store2.ExecutionClaim(ctx, child.ID); err == nil {
				seenAttempts.Store(c.ResumeAttempts)
			}
		},
	})
	runtime := agent.New(store2, agent.Options{Provider: models, Logger: discardAgentLogger()})
	runtime.Start(ctx)
	if err := runtime.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended: %v", err)
	}

	terminal := waitNewTerminalExecution(t, store2, child.ID, oldChildExec.ID)
	if terminal.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("resumed child execution = %+v, want succeeded", terminal)
	}
	waitClaimReleased(t, store2, child.ID)
	if seenAttempts.Load() != 3 {
		t.Fatalf("child resume_attempts during turn = %d, want 3 (2 prior + 1 shared budget increment)", seenAttempts.Load())
	}

	notes := waitForMessagesContaining(t, store2, parent.ID, "<subagent ", 1)
	found := 0
	for _, m := range notes {
		if strings.Contains(m.Text, child.ID) && strings.Contains(m.Text, `state="completed"`) && strings.Contains(m.Text, "recovered child answer") {
			found++
			if m.ID != rec.NotificationID {
				t.Fatalf("note ID = %s, want notificationID %s", m.ID, rec.NotificationID)
			}
		}
	}
	if found != 1 {
		t.Fatalf("matching subagent completion notes = %d, want 1", found)
	}
	childMsgs, err := store2.ListMessages(ctx, child.ID)
	if err != nil || len(messagesContaining(childMsgs, agent.ContinueAfterServerRestart)) != 1 {
		t.Fatalf("child restart prompt messages = %d, want 1", len(messagesContaining(childMsgs, agent.ContinueAfterServerRestart)))
	}
	if pending, err := store2.ListBackgroundNotifications(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("pending markers after delivery = %+v, %v", pending, err)
	}
	waitParentIdle(t, runtime, store2, parent.ID)
	if err := runtime.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown runtime: %v", err)
	}
	if err := store2.Close(); err != nil {
		t.Fatalf("Close store2: %v", err)
	}

	// Next restart: child already finished and notified — no re-execution, no
	// second notification.
	store3 := reopenAgentStore(t, dir)
	defer func() { _ = store3.Close() }()
	if _, err := agent.Recover(ctx, store3, discardAgentLogger()); err != nil {
		t.Fatalf("Recover third: %v", err)
	}
	models3 := fake.New(fake.Step{Deltas: []string{"should not run"}})
	r3 := agent.New(store3, agent.Options{Provider: models3, Logger: discardAgentLogger()})
	r3.Start(ctx)
	defer func() { _ = r3.Shutdown(context.Background()) }()
	if err := r3.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended third: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if models3.Calls() != 0 {
		t.Fatalf("third boot provider calls = %d, want 0", models3.Calls())
	}
	parentMsgs, err := store3.ListMessages(ctx, parent.ID)
	if err != nil || len(messagesContaining(parentMsgs, "<subagent ")) != 1 {
		t.Fatalf("third boot parent subagent notes = %d, want 1", len(messagesContaining(parentMsgs, "<subagent ")))
	}
}

// A running background subagent claim that has already used its 10-attempt
// budget is terminalized (resume_exhausted) without running the model and
// without resurrecting the claim, and the parent is notified once.
func TestSubagentRunningRecoverySharesExhaustedBudget(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store1, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	ws, err := store1.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	parent, err := store1.CreateSession(ctx, ws.ID, "parent")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	child, _ := seedClaimedBackgroundChild(t, store1, parent, agent.DefaultMaxResumeAttempts, state.BackgroundStatusRunning)
	if err := store1.Close(); err != nil {
		t.Fatalf("Close store1: %v", err)
	}

	store2 := reopenAgentStore(t, dir)
	defer func() { _ = store2.Close() }()
	if _, err := agent.Recover(ctx, store2, discardAgentLogger()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	models := fake.New(fake.Step{Deltas: []string{"must not run"}})
	runtime := agent.New(store2, agent.Options{Provider: models, Logger: discardAgentLogger()})
	runtime.Start(ctx)
	defer func() { _ = runtime.Shutdown(context.Background()) }()
	if err := runtime.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended: %v", err)
	}

	waitClaimReleased(t, store2, child.ID)
	latest, err := store2.LatestExecution(ctx, child.ID)
	if err != nil || latest.Status != protocol.ExecutionStatusFailed || latest.Code != agent.ResumeExhaustedCode {
		t.Fatalf("exhausted child execution = %+v, %v", latest, err)
	}
	notes := waitForMessagesContaining(t, store2, parent.ID, "<subagent ", 1)
	if len(notes) != 1 || !strings.Contains(notes[0].Text, `state="error"`) ||
		!strings.Contains(notes[0].Text, agent.ResumeExhaustedMessage) {
		t.Fatalf("exhaustion note = %+v", notes)
	}
	time.Sleep(100 * time.Millisecond)
	for _, req := range models.Requests() {
		if requestMentions(req, "subtask prompt") {
			t.Fatalf("exhausted child prompt reached the model: %+v", req.Messages)
		}
	}
	childMsgs := mustMessages(t, store2, child.ID)
	if len(messagesContaining(childMsgs, "must not run")) != 0 {
		t.Fatalf("exhausted child produced assistant output: %+v", childMsgs)
	}
}

// Completed-but-unnotified subagent markers (and running markers whose child
// already reached a terminal execution and released its claim) are delivered
// from durable results without re-executing the child. Parent resume follows
// the upstream suspended set: a parent in the suspended set is not woken by
// the note, while an idle parent is woken once.
func TestSubagentCompletedAndUnclaimedRecoveryNeverReexecutes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store1, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	ws, err := store1.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	idleParent, err := store1.CreateSession(ctx, ws.ID, "idle parent")
	if err != nil {
		t.Fatalf("CreateSession idle parent: %v", err)
	}
	child1, err := store1.CreateChildSession(ctx, idleParent.ID, "completed child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	assistantMsg := protocol.NewID(protocol.PrefixMessage)
	if _, err := store1.AppendBatch(ctx, child1.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: assistantMsg, Step: 1}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{MessageID: assistantMsg, Text: "child finished before crash"}),
		eventInput(t, protocol.EventExecutionSucceeded, &protocol.ExecutionSucceededData{}),
	); err != nil {
		t.Fatalf("seed child1 succeeded: %v", err)
	}
	// Status still running in marker, but child already succeeded and claim is
	// gone (crash between child terminal and watcher update).
	unclaimedID := protocol.NewID(protocol.PrefixMessage)
	if err := store1.PutBackgroundNotification(ctx, state.BackgroundNotification{
		NotificationID: unclaimedID, JobID: child1.ID, Kind: state.BackgroundKindSubagent,
		SessionID: idleParent.ID, ParentID: idleParent.ID, ChildID: child1.ID,
		Description: child1.Title, Status: state.BackgroundStatusRunning,
	}); err != nil {
		t.Fatalf("Put unclaimed marker: %v", err)
	}

	// A genuinely completed-status marker on a second child whose parent also
	// holds a root claim: the note must be admitted resume:false and the root
	// claim resumed once afterwards.
	parent2, err := store1.CreateSession(ctx, ws.ID, "claimed parent")
	if err != nil {
		t.Fatalf("CreateSession parent2: %v", err)
	}
	child2, err := store1.CreateChildSession(ctx, parent2.ID, "done child", "")
	if err != nil {
		t.Fatalf("CreateChildSession child2: %v", err)
	}
	doneID := protocol.NewID(protocol.PrefixMessage)
	if err := store1.PutBackgroundNotification(ctx, state.BackgroundNotification{
		NotificationID: doneID, JobID: child2.ID, Kind: state.BackgroundKindSubagent,
		SessionID: parent2.ID, ParentID: parent2.ID, ChildID: child2.ID,
		Description: child2.Title, Status: state.BackgroundStatusCompleted, Output: "persisted subagent result",
	}); err != nil {
		t.Fatalf("Put completed marker: %v", err)
	}
	seedClaimedOpenTurn(t, store1, parent2, "interrupted root prompt")

	if err := store1.Close(); err != nil {
		t.Fatalf("Close store1: %v", err)
	}

	store2 := reopenAgentStore(t, dir)
	defer func() { _ = store2.Close() }()
	if _, err := agent.Recover(ctx, store2, discardAgentLogger()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	models := fake.New()
	runtime := agent.New(store2, agent.Options{Provider: models, Logger: discardAgentLogger()})
	runtime.Start(ctx)
	defer func() { _ = runtime.Shutdown(context.Background()) }()
	if err := runtime.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended: %v", err)
	}

	// Parent1 is idle and not suspended: its completion note wakes it once.
	waitForMessagesContaining(t, store2, idleParent.ID, "child finished before crash", 1)
	waitClaimReleased(t, store2, parent2.ID)
	// Parent2's root claim resumed once and saw the note in its history.
	waitForMessagesContaining(t, store2, parent2.ID, "persisted subagent result", 1)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		pending, _ := store2.ListBackgroundNotifications(ctx)
		if len(pending) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pending, _ := store2.ListBackgroundNotifications(ctx); len(pending) != 0 {
		t.Fatalf("markers left pending = %+v", pending)
	}
	// Neither child was re-executed (parent1 may run a turn for its note, and
	// parent2 resumes its root claim and consumes the steered child note).
	time.Sleep(200 * time.Millisecond)
	for _, p2Msg := range messagesContaining(mustMessages(t, store2, parent2.ID), "persisted subagent result") {
		if p2Msg.ID != doneID {
			t.Fatalf("persisted note message ID = %s, want %s", p2Msg.ID, doneID)
		}
	}
	// child1 received no new execution beyond the seeded one.
	if got := countEventType(readAllSessionEvents(t, store2, child1.ID), protocol.EventExecutionStarted); got != 1 {
		t.Fatalf("child1 execution.started count = %d, want 1 (no re-execution)", got)
	}
	if got := countEventType(readAllSessionEvents(t, store2, child2.ID), protocol.EventExecutionStarted); got != 0 {
		t.Fatalf("child2 execution.started count = %d, want 0 (no re-execution)", got)
	}
}

func mustMessages(t *testing.T, store *state.Store, sessionID string) []state.Message {
	t.Helper()
	msgs, err := store.ListMessages(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("ListMessages %s: %v", sessionID, err)
	}
	return msgs
}

// Deleting a parent cascades its subagent markers; a marker whose recorded
// parent does not match the child's actual parent is cleaned without
// notifying either session.
func TestSubagentRecoveryCleansDeletedParentAndMismatchedRelation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store1, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	ws, err := store1.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	pA, err := store1.CreateSession(ctx, ws.ID, "parent A")
	if err != nil {
		t.Fatalf("CreateSession A: %v", err)
	}
	pB, err := store1.CreateSession(ctx, ws.ID, "parent B")
	if err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}
	childB, err := store1.CreateChildSession(ctx, pB.ID, "child of B", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	// Marker claims parent A while child belongs to B. FK allows both rows;
	// relationship validation must reject and clean it.
	mismatchID := protocol.NewID(protocol.PrefixMessage)
	if err := store1.PutBackgroundNotification(ctx, state.BackgroundNotification{
		NotificationID: mismatchID, JobID: childB.ID, Kind: state.BackgroundKindSubagent,
		SessionID: pA.ID, ParentID: pA.ID, ChildID: childB.ID,
		Description: "mismatch", Status: state.BackgroundStatusCompleted, Output: "wrong parent secret",
	}); err != nil {
		t.Fatalf("Put mismatch marker: %v", err)
	}
	// Parent deleted before close: FK cascade removes its markers immediately.
	pDeleted, err := store1.CreateSession(ctx, ws.ID, "to delete")
	if err != nil {
		t.Fatalf("CreateSession deleted: %v", err)
	}
	childDel, err := store1.CreateChildSession(ctx, pDeleted.ID, "child of deleted", "")
	if err != nil {
		t.Fatalf("CreateChildSession del: %v", err)
	}
	delMarkerID := protocol.NewID(protocol.PrefixMessage)
	if err := store1.PutBackgroundNotification(ctx, state.BackgroundNotification{
		NotificationID: delMarkerID, JobID: childDel.ID, Kind: state.BackgroundKindSubagent,
		SessionID: pDeleted.ID, ParentID: pDeleted.ID, ChildID: childDel.ID,
		Description: "deleted", Status: state.BackgroundStatusCompleted, Output: "should vanish",
	}); err != nil {
		t.Fatalf("Put deleted-parent marker: %v", err)
	}
	if err := store1.DeleteSession(ctx, pDeleted.ID); err != nil {
		t.Fatalf("DeleteSession parent: %v", err)
	}
	if _, err := store1.BackgroundNotification(ctx, delMarkerID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("cascade did not remove marker on parent delete: %v", err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("Close store1: %v", err)
	}

	store2 := reopenAgentStore(t, dir)
	defer func() { _ = store2.Close() }()
	if _, err := agent.Recover(ctx, store2, discardAgentLogger()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	models := fake.New()
	runtime := agent.New(store2, agent.Options{Provider: models, Logger: discardAgentLogger()})
	runtime.Start(ctx)
	defer func() { _ = runtime.Shutdown(context.Background()) }()
	if err := runtime.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended: %v", err)
	}
	if _, err := store2.BackgroundNotification(ctx, mismatchID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("mismatch marker after recovery = %v, want cleaned", err)
	}
	for _, id := range []string{pA.ID, pB.ID, childB.ID} {
		if msgs := messagesContaining(mustMessages(t, store2, id), "<subagent"); len(msgs) != 0 {
			t.Fatalf("session %s received unexpected subagent note: %+v", id, msgs)
		}
	}
	if models.Calls() != 0 {
		t.Fatalf("provider calls = %d, want 0", models.Calls())
	}
}

// Pending background shell notices are admitted before recovered subagent or
// root executions start, and restart recovery never auto-approves or re-runs
// an interrupted tool call left open by the crash.
func TestBackgroundRecoveryOrderBeforeRootAndNoPermissionAutoApprove(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store1, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store1.Close() })
	ws, err := store1.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	root, err := store1.CreateSession(ctx, ws.ID, "root")
	if err != nil {
		t.Fatalf("CreateSession root: %v", err)
	}
	_, item, err := store1.AdmitPrompt(ctx, root.ID,
		state.Prompt{Text: "root task", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	canary := filepath.Join(t.TempDir(), "unapproved-ran.txt")
	shellInput, err := json.Marshal(map[string]string{"command": "touch " + canary})
	if err != nil {
		t.Fatalf("encode shell input: %v", err)
	}
	msgID := protocol.NewID(protocol.PrefixMessage)
	execs, err := store1.AppendClaimedBatch(ctx, root.ID,
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: "open"}),
		eventInput(t, protocol.EventStepStarted, &protocol.StepStartedData{Step: 1, MessageID: msgID}),
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: msgID, Step: 1}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: "call_unapproved_bg", Tool: "shell",
			Input: json.RawMessage(shellInput), MessageID: msgID,
		}),
	)
	if err != nil || len(execs) == 0 {
		t.Fatalf("seed open tool call: %v", err)
	}
	shellNoteID := protocol.NewID(protocol.PrefixMessage)
	if err := store1.PutBackgroundNotification(ctx, state.BackgroundNotification{
		NotificationID: shellNoteID, JobID: "job_order_shell", Kind: state.BackgroundKindShell,
		SessionID: root.ID, Command: "sleep 10", Status: state.BackgroundStatusRunning,
	}); err != nil {
		t.Fatalf("Put shell marker: %v", err)
	}
	_, _ = seedClaimedBackgroundChild(t, store1, root, 0, state.BackgroundStatusRunning)
	if err := store1.Close(); err != nil {
		t.Fatalf("Close store1: %v", err)
	}

	store2 := reopenAgentStore(t, dir)
	defer func() { _ = store2.Close() }()
	if _, err := agent.Recover(ctx, store2, discardAgentLogger()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	models := fake.New(fake.Step{Deltas: []string{"finished turn"}})
	provider := &shellNoteCheckedProvider{t: t, inner: models, store: store2, rootID: root.ID, shellNoteID: shellNoteID}
	runtime := agent.New(store2, agent.Options{Provider: provider, Logger: discardAgentLogger()})
	runtime.Start(ctx)
	defer func() { _ = runtime.Shutdown(context.Background()) }()
	if err := runtime.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended: %v", err)
	}

	waitForMessagesContaining(t, store2, root.ID, "<subagent ", 1)
	waitClaimReleased(t, store2, root.ID)

	events := readAllSessionEvents(t, store2, root.ID)
	shellNoteSeq := int64(0)
	var execStartSeqs []int64
	openToolFailed := false
	for _, e := range events {
		switch e.Type {
		case protocol.EventMessageCreated:
			var d protocol.MessageCreatedData
			if err := json.Unmarshal(e.Data, &d); err == nil && d.MessageID == shellNoteID {
				shellNoteSeq = e.Seq
			}
		case protocol.EventExecutionStarted:
			execStartSeqs = append(execStartSeqs, e.Seq)
		case protocol.EventToolFailed:
			var d protocol.ToolFailedData
			if err := json.Unmarshal(e.Data, &d); err == nil && d.ToolCallID == "call_unapproved_bg" &&
				d.Error.Type == "server_restarted" {
				openToolFailed = true
			}
		}
	}
	if shellNoteSeq == 0 || !openToolFailed {
		t.Fatalf("shellNoteSeq=%d openToolFailed=%v, want shell note admitted and open tool failed", shellNoteSeq, openToolFailed)
	}
	// At least the crashed turn plus one post-recovery turn ran, and the shell
	// restart notice was admitted before root's first post-recovery execution.
	if len(execStartSeqs) < 2 {
		t.Fatalf("root execution.started count = %d, want at least 2 (crashed turn + resumed turn)", len(execStartSeqs))
	}
	if shellNoteSeq > execStartSeqs[1] {
		t.Fatalf("shell notice seq %d after root post-recovery execution.started seq %d", shellNoteSeq, execStartSeqs[1])
	}
	if _, err := os.Stat(canary); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unapproved shell command ran during background/root recovery: %v", err)
	}
	if provider.calls.Load() < 2 {
		t.Fatalf("expected resumed child and root model calls, got %d", provider.calls.Load())
	}
}

type shellNoteCheckedProvider struct {
	t           *testing.T
	inner       *fake.Provider
	store       *state.Store
	rootID      string
	shellNoteID string
	calls       atomic.Int64
}

func (p *shellNoteCheckedProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	msgs, err := p.store.ListMessages(ctx, p.rootID)
	if err != nil {
		p.t.Errorf("ListMessages before model stream: %v", err)
	}
	found := false
	for _, m := range msgs {
		if m.ID == p.shellNoteID {
			found = true
			break
		}
	}
	if !found {
		p.t.Errorf("model stream started before recovered shell notification was admitted to parent")
	}
	p.calls.Add(1)
	return p.inner.Stream(ctx, req)
}

func requestMentions(req fake.Request, needle string) bool {
	for _, m := range req.Messages {
		if strings.Contains(m.Text, needle) {
			return true
		}
	}
	return false
}

func waitParentIdle(t *testing.T, runtime *agent.Runtime, store *state.Store, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, claimErr := store.ExecutionClaim(context.Background(), sessionID)
		items, _ := store.ListInbox(context.Background(), sessionID)
		if errors.Is(claimErr, state.ErrNotFound) && len(items) == 0 && !runtime.Active(sessionID) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("session %s did not become idle after background notification", sessionID)
}
