package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// TestActivitySeedsFromSyncJobsAndBusyChildren protects the capsule's first
// frame: a focused session's sync read carries its background jobs, and the
// summary list's busy child session is the running subagent.
func TestActivitySeedsFromSyncJobsAndBusyChildren(t *testing.T) {
	t.Parallel()

	const child = "ses_0192f3a3-7b1c-7d2e-8f3a-123456789abc"
	fake := newFakeServer()
	sync := emptySync(protocol.ID(testSession))
	sync.Jobs = []protocol.JobSummary{
		{
			ID: "job_0192f3a0-7b1c-7d2e-8f3a-123456789abc", SessionID: testSession,
			Command: "npm test", Status: protocol.JobStatusRunning, Started: 100,
		},
		{
			ID: "job_0192f3a1-7b1c-7d2e-8f3a-123456789abc", SessionID: testSession,
			Command: "npm run lint", Status: protocol.JobStatusCompleted, Started: 50,
			Ended: protocol.NewOptInt64(80),
		},
	}
	fake.setSync(protocol.ID(testSession), sync)
	fake.setSummaries([]protocol.Session{
		{
			ID: testSession, WorkspaceID: testWorkspace, Directory: "/repo",
			Title: "Parent", Status: protocol.SessionStatusBusy, Created: 1, Updated: 90,
		},
		{
			ID: child, WorkspaceID: testWorkspace, Directory: "/repo",
			Title: "Audit the plan", Status: protocol.SessionStatusBusy, Depth: protocol.NewOptInt64(1),
			ParentID: protocol.NewOptID(protocol.ID(testSession)), Created: 60, Updated: 70,
		},
	})

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitCore(t, func() bool {
		proj, ok := server.Session(protocol.ID(testSession))
		return ok && len(proj.Activity.Jobs) == 2 && len(proj.Activity.Subagents) == 1
	}, "the activity seed to land")

	proj, _ := server.Session(protocol.ID(testSession))
	if proj.Activity.Jobs[0].Status != clientcore.ActivityRunning ||
		proj.Activity.Jobs[1].Status != clientcore.ActivityCompleted {
		t.Errorf("jobs = %+v, want one running and one completed", proj.Activity.Jobs)
	}
	agent := proj.Activity.Subagents[0]
	if agent.ChildSessionID != child || agent.Status != clientcore.ActivityRunning ||
		agent.Title != "Audit the plan" || agent.StartedAt != 70 {
		t.Errorf("subagent = %+v, want the busy child as a running row", agent)
	}
}

// TestActivityJobUpdatesAndUserBoundary protects the batch lifecycle:
// job.updated moves a job from running to ended, a completion note leaves
// the batch alone, a real prompt closes the ended detail list, and the next
// activity start resets the old batch's counts.
func TestActivityJobUpdatesAndUserBoundary(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	const jobRunning = "job_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	fake.publish(controlEvent(protocol.EventJobUpdated, protocol.JobUpdatedData{
		JobID: jobRunning, SessionID: testSession, Status: "running",
		Command: "sleep 30", StartedAt: 100,
	}, protocol.ID(testSession)))
	awaitCore(t, func() bool {
		proj, ok := server.Session(protocol.ID(testSession))
		return ok && len(proj.Activity.Jobs) == 1 &&
			proj.Activity.Jobs[0].Status == clientcore.ActivityRunning
	}, "the running job to appear")

	// End the job at 200: it stays in the batch, no longer running.
	fake.publish(controlEvent(protocol.EventJobUpdated, protocol.JobUpdatedData{
		JobID: jobRunning, SessionID: testSession, Status: "completed",
		Command: "sleep 30", StartedAt: 100, EndedAt: 200,
	}, protocol.ID(testSession)))
	awaitCore(t, func() bool {
		proj, ok := server.Session(protocol.ID(testSession))
		return ok && proj.Activity.Jobs[0].Status == clientcore.ActivityCompleted &&
			proj.Activity.Jobs[0].EndedAt == 200
	}, "the job to complete")

	// A job completion note is system input: it must not close the batch.
	note := durableEvent(protocol.EventInboxEnqueued, protocol.InboxEnqueuedData{
		ItemID: testMessage, MessageID: testMessage, Delivery: protocol.InboxDeliverySteer,
		SourceType: "job", SourceID: jobRunning,
	}, protocol.ID(testSession), 1, protocol.EventVersion1)
	note.Created = 210
	fake.publish(note)
	awaitCore(t, func() bool {
		proj, _ := server.Session(protocol.ID(testSession))
		return len(proj.Inbox) == 1
	}, "the job completion note to arrive")
	if proj, _ := server.Session(protocol.ID(testSession)); proj.Activity.SummaryDismissedAt != 0 {
		t.Fatalf("job note dismissed the batch at %d", proj.Activity.SummaryDismissedAt)
	}

	// A real user prompt admitted at 300 closes the ended detail list.
	prompt := durableEvent(protocol.EventInboxEnqueued, protocol.InboxEnqueuedData{
		ItemID:    "msg_0192f3a1-7b1c-7d2e-8f3a-123456789abc",
		MessageID: "msg_0192f3a1-7b1c-7d2e-8f3a-123456789abc",
		Delivery:  protocol.InboxDeliveryQueue,
	}, protocol.ID(testSession), 2, protocol.EventVersion1)
	prompt.Created = 300
	fake.publish(prompt)
	awaitCore(t, func() bool {
		proj, _ := server.Session(protocol.ID(testSession))
		return proj.Activity.SummaryDismissedAt == 300
	}, "the user prompt to dismiss the ended list")

	// A new activity start advances the batch: the old ended job leaves.
	fake.publish(controlEvent(protocol.EventJobUpdated, protocol.JobUpdatedData{
		JobID: "job_0192f3a2-7b1c-7d2e-8f3a-123456789abc", SessionID: testSession,
		Status: "running", Command: "make build", StartedAt: 400,
	}, protocol.ID(testSession)))
	awaitCore(t, func() bool {
		proj, _ := server.Session(protocol.ID(testSession))
		return proj.Activity.SummaryDismissedAt == 0 && len(proj.Activity.Jobs) == 1
	}, "the new activity to reset the batch")
	if proj, _ := server.Session(protocol.ID(testSession)); proj.Activity.Jobs[0].Command != "make build" {
		t.Errorf("jobs = %+v, want only the new running job", proj.Activity.Jobs)
	}
}

// TestActivityChildSessionEventsReachFocusedParent protects the aggregation:
// an unfocused child session's execution events advance the focused parent's
// capsule through their terminal result, and a failure stays failed.
func TestActivityChildSessionEventsReachFocusedParent(t *testing.T) {
	t.Parallel()

	const child = "ses_0192f3a3-7b1c-7d2e-8f3a-123456789abc"
	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.setSummaries([]protocol.Session{
		{
			ID: testSession, WorkspaceID: testWorkspace, Directory: "/repo",
			Title: "Parent", Status: protocol.SessionStatusBusy, Created: 1, Updated: 50,
		},
		{
			ID: child, WorkspaceID: testWorkspace, Directory: "/repo",
			Title: "Run the tests", Status: protocol.SessionStatusIdle, Depth: protocol.NewOptInt64(1),
			ParentID: protocol.NewOptID(protocol.ID(testSession)), Created: 10, Updated: 20,
		},
	})
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitCore(t, func() bool {
		proj, ok := server.Session(protocol.ID(testSession))
		return ok && len(proj.Activity.Subagents) == 0
	}, "an idle child not to seed")

	started := durableEvent(protocol.EventExecutionStarted,
		protocol.ExecutionStartedData{Model: "openai/gpt-test"}, protocol.ID(child), 1, protocol.EventVersion1)
	started.Created = 100
	fake.publish(started)
	awaitCore(t, func() bool {
		proj, _ := server.Session(protocol.ID(testSession))
		return len(proj.Activity.Subagents) == 1 &&
			proj.Activity.Subagents[0].Status == clientcore.ActivityRunning
	}, "the child start to enter the parent's activity")

	failed := durableEvent(protocol.EventExecutionFailed,
		protocol.ExecutionFailedData{Code: "provider_unavailable", Message: "no provider"},
		protocol.ID(child), 2, protocol.EventVersion1)
	failed.Created = 180
	fake.publish(failed)
	awaitCore(t, func() bool {
		proj, _ := server.Session(protocol.ID(testSession))
		return len(proj.Activity.Subagents) == 1 &&
			proj.Activity.Subagents[0].Status == clientcore.ActivityFailed
	}, "the child failure to settle in the parent's activity")
	proj, _ := server.Session(protocol.ID(testSession))
	agent := proj.Activity.Subagents[0]
	if agent.Title != "Run the tests" || agent.StartedAt != 100 || agent.EndedAt != 180 {
		t.Errorf("subagent = %+v, want the child's title and timing", agent)
	}
}

// TestActivitySurvivesFocusSwitch protects the retained activity batch: a
// dismissed job and an ended subagent keep their state when the user views
// another session and returns, and the sync read's jobs reconcile the job
// rows without resurrecting a dismissed ended item.
func TestActivitySurvivesFocusSwitch(t *testing.T) {
	t.Parallel()

	const child = "ses_0192f3a3-7b1c-7d2e-8f3a-123456789abc"
	const job = "job_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	fake := newFakeServer()
	parentSync := emptySync(protocol.ID(testSession))
	parentSync.Jobs = []protocol.JobSummary{{
		ID: job, SessionID: testSession, Command: "npm test",
		Status: protocol.JobStatusRunning, Started: 100,
	}}
	fake.setSync(protocol.ID(testSession), parentSync)
	fake.setSync(protocol.ID(testSession2), emptySync(protocol.ID(testSession2)))
	fake.setSummaries([]protocol.Session{
		{ID: testSession, WorkspaceID: testWorkspace, Directory: "/repo", Title: "Parent", Status: protocol.SessionStatusBusy, Created: 1, Updated: 50},
		{ID: testSession2, WorkspaceID: testWorkspace, Directory: "/repo", Title: "Other", Status: protocol.SessionStatusIdle, Created: 2, Updated: 60},
		{ID: child, WorkspaceID: testWorkspace, Directory: "/repo", Title: "Run the tests", Status: protocol.SessionStatusBusy,
			Depth: protocol.NewOptInt64(1), ParentID: protocol.NewOptID(protocol.ID(testSession)), Created: 10, Updated: 70},
	})
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitCore(t, func() bool {
		proj, ok := server.Session(protocol.ID(testSession))
		return ok && len(proj.Activity.Subagents) == 1
	}, "the seed to land")

	// The job ends, the child fails, and a real prompt closes the detail
	// list at 300.
	ended := controlEvent(protocol.EventJobUpdated, protocol.JobUpdatedData{
		JobID: job, SessionID: testSession, Status: "completed", Command: "npm test",
		StartedAt: 100, EndedAt: 200,
	}, protocol.ID(testSession))
	fake.publish(ended)
	failed := durableEvent(protocol.EventExecutionFailed,
		protocol.ExecutionFailedData{Code: "provider_unavailable", Message: "no provider"},
		protocol.ID(child), 1, protocol.EventVersion1)
	failed.Created = 220
	fake.publish(failed)
	prompt := durableEvent(protocol.EventInboxEnqueued, protocol.InboxEnqueuedData{
		ItemID: testMessage, MessageID: testMessage, Delivery: protocol.InboxDeliveryQueue,
	}, protocol.ID(testSession), 2, protocol.EventVersion1)
	prompt.Created = 300
	fake.publish(prompt)
	awaitCore(t, func() bool {
		proj, _ := server.Session(protocol.ID(testSession))
		return proj.Activity.SummaryDismissedAt == 300 &&
			len(proj.Activity.Jobs) == 1 && proj.Activity.Jobs[0].Status == clientcore.ActivityCompleted &&
			proj.Activity.Subagents[0].Status == clientcore.ActivityFailed
	}, "the batch to settle before switching away")

	// Switch to another session and back: the sync read carries the ended job
	// now, and the retained batch keeps its dismissal and ended child.
	parentSync.Jobs[0].Status = protocol.JobStatusCompleted
	parentSync.Jobs[0].Ended = protocol.NewOptInt64(200)
	if err := server.SetFocus(clientcore.IDs(protocol.ID(testSession2))); err != nil {
		t.Fatalf("SetFocus other: %v", err)
	}
	awaitCore(t, func() bool {
		_, ok := server.Session(protocol.ID(testSession2))
		return ok
	}, "the other session to sync")
	if err := server.SetFocus(clientcore.IDs(protocol.ID(testSession))); err != nil {
		t.Fatalf("SetFocus parent: %v", err)
	}
	awaitCore(t, func() bool {
		proj, ok := server.Session(protocol.ID(testSession))
		return ok && len(proj.Activity.Jobs) == 1 && len(proj.Activity.Subagents) == 1
	}, "the parent to sync back")
	proj, _ := server.Session(protocol.ID(testSession))
	if proj.Activity.SummaryDismissedAt != 300 {
		t.Errorf("dismissed boundary = %d, want 300 retained across focus switch", proj.Activity.SummaryDismissedAt)
	}
	if proj.Activity.Subagents[0].Status != clientcore.ActivityFailed || proj.Activity.Subagents[0].EndedAt != 220 {
		t.Errorf("subagent = %+v, want the retained failed result", proj.Activity.Subagents[0])
	}
}

// TestActivitySeedsDurableSubagentRowsFromSync protects the restart path
// against the server's durable subagent activity: a fresh client with no
// prior memory restores running and ended child rows from the sync read,
// including the ended row's result and timing.
func TestActivitySeedsDurableSubagentRowsFromSync(t *testing.T) {
	t.Parallel()

	const runningChild = "ses_0192f3a3-7b1c-7d2e-8f3a-123456789abc"
	const failedChild = "ses_0192f3a4-7b1c-7d2e-8f3a-123456789abc"
	fake := newFakeServer()
	sync := emptySync(protocol.ID(testSession))
	sync.Subagents = []protocol.SubagentActivity{
		{
			ChildSessionID: runningChild, Title: "Audit the plan",
			Status: protocol.SubagentActivityStatusRunning, StartedAt: 100,
		},
		{
			ChildSessionID: failedChild, Title: "Run the tests",
			Status: protocol.SubagentActivityStatusFailed, StartedAt: 60,
			EndedAt: protocol.NewOptInt64(90),
		},
	}
	fake.setSync(protocol.ID(testSession), sync)
	// No child summaries: the durable sync rows alone restore the batch.
	fake.setSummaries([]protocol.Session{{
		ID: testSession, WorkspaceID: testWorkspace, Directory: "/repo",
		Title: "Parent", Status: protocol.SessionStatusBusy, Created: 1, Updated: 90,
	}})

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitCore(t, func() bool {
		proj, ok := server.Session(protocol.ID(testSession))
		return ok && len(proj.Activity.Subagents) == 2
	}, "the durable subagent rows to seed")

	proj, _ := server.Session(protocol.ID(testSession))
	byID := map[string]clientcore.ActivitySubagent{}
	for _, agent := range proj.Activity.Subagents {
		byID[agent.ChildSessionID] = agent
	}
	if row := byID[runningChild]; row.Status != clientcore.ActivityRunning || row.Title != "Audit the plan" || row.StartedAt != 100 {
		t.Errorf("running child = %+v", row)
	}
	if row := byID[failedChild]; row.Status != clientcore.ActivityFailed || row.Title != "Run the tests" || row.StartedAt != 60 || row.EndedAt != 90 {
		t.Errorf("failed child = %+v", row)
	}
}
