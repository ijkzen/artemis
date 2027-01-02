//go:build unix

package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// runtimeServerWithDir is runtimeServerWith with an explicit state directory,
// for restart tests.
func runtimeServerWithDir(t *testing.T, dir string, agentOpts agent.Options, permissions permission.Config) (*daemon.Server, *sdk.Client) {
	t.Helper()
	d, err := daemon.Start(context.Background(), daemon.Options{
		StateDir:    dir,
		ConfigHome:  t.TempDir(),
		Logger:      quietLogger(),
		Agent:       agentOpts,
		Permissions: permissions,
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	transport := clientkit.NewHandlerTransport(d.Handler())
	client, err := sdk.NewClient(sdk.Config{
		Transport: transport,
		Token:     sdk.StaticToken(d.LocalToken()),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = transport.Close()
		_ = d.Shutdown(context.Background())
	})
	return d, client
}

// jobToolSuccess returns the shell tool success event and its decoded data.
func jobToolSuccess(t *testing.T, events <-chan protocol.EventEnvelope) (*protocol.ToolSuccessData, map[string]any) {
	t.Helper()
	envelope := waitEvent(t, events, protocol.EventToolSuccess)
	data, ok := decodeEvent(t, envelope).(*protocol.ToolSuccessData)
	if !ok {
		t.Fatalf("tool success = %T", decodeEvent(t, envelope))
	}
	var metadata map[string]any
	if err := json.Unmarshal(data.Metadata, &metadata); err != nil {
		t.Fatalf("decode tool metadata: %v", err)
	}
	return data, metadata
}

// waitJobCompleted polls until the job reaches a terminal status.
func waitJobCompleted(t *testing.T, ctx context.Context, client *sdk.Client, sessionID protocol.ID, jobID protocol.ID) *protocol.JobDetail {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		job, err := client.GetJob(ctx, sessionID, jobID)
		if err != nil {
			t.Fatalf("GetJob: %v", err)
		}
		if job.Status != protocol.JobStatusRunning {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s stayed %s", jobID, job.Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestBackgroundShellCompletesIntoTheInbox is the product seam for a
// background shell call: the call returns at once, the job streams bounded
// output, and its completion is a steer inbox item.
func TestBackgroundShellCompletesIntoTheInbox(t *testing.T) {
	t.Parallel()
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{
			ID:    "provider_call_1",
			Name:  "bash",
			Input: `{"command":"printf 'job says hi\\n'","background":true}`,
		}}},
		fake.Step{Deltas: []string{"Started."}},
		fake.Step{Deltas: []string{"Completion noted."}},
	)
	_, client := runtimeServerWith(t, agent.Options{Provider: model}, shellAllowed())
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "start a job"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	success, metadata := jobToolSuccess(t, events)
	jobID, _ := metadata["jobID"].(string)
	if jobID == "" {
		t.Fatalf("metadata = %+v, want a jobID", metadata)
	}
	if metadata["status"] != "running" {
		t.Fatalf("metadata status = %v, want running", metadata["status"])
	}
	outputPath, _ := metadata["outputPath"].(string)
	if !strings.Contains(outputPath, "tool-output") || !strings.HasSuffix(outputPath, ".log") {
		t.Fatalf("outputPath = %q, want a tool-output job log", outputPath)
	}
	if !strings.Contains(contentText(success.Content), "Command moved to the background") {
		t.Fatalf("result = %q", contentText(success.Content))
	}

	job := waitJobCompleted(t, ctx, client, session.ID, protocol.ID(jobID))
	if !strings.Contains(job.Output, "job says hi") {
		t.Fatalf("job output = %q, want the command output", job.Output)
	}
	if job.ExitCode.Or(-1) != 0 {
		t.Fatalf("job exit code = %v, want 0", job.ExitCode)
	}

	// The completion is a durable steer item whose text is the contract's
	// <shell> block.
	deadline := time.Now().Add(10 * time.Second)
	messageID := ""
	for {
		var noteSeen, steerSeen bool
		for _, envelope := range readLog(t, ctx, client, session.ID, 0) {
			switch envelope.Type {
			case protocol.EventMessageCreated:
				created, ok := decodeEvent(t, envelope).(*protocol.MessageCreatedData)
				if !ok {
					continue
				}
				if strings.HasPrefix(created.Text, `<shell id="`+jobID+`" state="completed"`) {
					noteSeen = true
					messageID = created.MessageID
				}
			case protocol.EventInboxEnqueued:
				enqueued, ok := decodeEvent(t, envelope).(*protocol.InboxEnqueuedData)
				if !ok {
					continue
				}
				if messageID != "" && enqueued.ItemID == messageID &&
					enqueued.Delivery == protocol.InboxDeliverySteer &&
					enqueued.SourceType == "job" && enqueued.SourceID == jobID {
					steerSeen = true
				}
			}
		}
		if noteSeen && steerSeen {
			if syncView, syncErr := client.SessionSync(ctx, session.ID); syncErr == nil {
				foundSyncNotice := false
				for _, m := range syncView.Messages {
					if m.ID == protocol.ID(messageID) {
						foundSyncNotice = m.Notice.Or("") == protocol.MessageNoticeJobNotification &&
							m.Metadata.Or(nil)["jobID"] == jobID &&
							m.Metadata.Or(nil)["status"] == "completed"
					}
				}
				if !foundSyncNotice {
					t.Fatalf("SessionSync message %s missing job_notification notice metadata: %+v", messageID, syncView.Messages)
				}
			} else {
				t.Fatalf("SessionSync: %v", syncErr)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("completion note seen=%v steer=%v", noteSeen, steerSeen)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestCancelBackgroundShellJob cancels a running job through the SDK and
// asserts the cancelled completion state.
func TestCancelBackgroundShellJob(t *testing.T) {
	t.Parallel()
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{
			ID:    "provider_call_1",
			Name:  "bash",
			Input: `{"command":"sleep 30","background":true}`,
		}}},
		fake.Step{Deltas: []string{"Started."}},
	)
	_, client := runtimeServerWith(t, agent.Options{Provider: model}, shellAllowed())
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "start a long job"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	_, metadata := jobToolSuccess(t, events)
	jobID := protocol.ID(metadata["jobID"].(string))

	if err := client.CancelJob(ctx, session.ID, jobID); err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	job := waitJobCompleted(t, ctx, client, session.ID, jobID)
	if job.Status != protocol.JobStatusCancelled {
		t.Fatalf("status = %s, want cancelled", job.Status)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		cancelled := false
		for _, envelope := range readLog(t, ctx, client, session.ID, 0) {
			if envelope.Type != protocol.EventMessageCreated {
				continue
			}
			created, ok := decodeEvent(t, envelope).(*protocol.MessageCreatedData)
			if ok && strings.HasPrefix(created.Text, `<shell id="`+string(jobID)+`" state="cancelled"`) {
				cancelled = true
			}
		}
		if cancelled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no cancelled completion note reached the log")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestJobNotFound keeps the SDK job errors typed.
func TestJobNotFound(t *testing.T) {
	t.Parallel()
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: fake.New()})
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")
	_, err := client.GetJob(context.Background(), session.ID,
		protocol.ID("job_0192f3a0-7b1c-7d2e-8f3a-123456789abc"))
	var apiErr *sdk.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "job_not_found" {
		t.Fatalf("GetJob error = %v, want job_not_found", err)
	}
}

// TestInterruptCancelsBackgroundJob proves a session interrupt stops the
// session's running jobs, as the core-tool contract requires.
func TestInterruptCancelsBackgroundJob(t *testing.T) {
	t.Parallel()
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{
			ID:    "provider_call_1",
			Name:  "bash",
			Input: `{"command":"sleep 30","background":true}`,
		}}},
		fake.Step{Deltas: []string{"Started."}},
		fake.Step{Deltas: []string{"Interrupted."}},
	)
	_, client := runtimeServerWith(t, agent.Options{Provider: model}, shellAllowed())
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "start a long job"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	_, metadata := jobToolSuccess(t, events)
	jobID := protocol.ID(metadata["jobID"].(string))
	if err := client.Interrupt(ctx, session.ID); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	job := waitJobCompleted(t, ctx, client, session.ID, jobID)
	if job.Status != protocol.JobStatusCancelled {
		t.Fatalf("status after interrupt = %s, want cancelled", job.Status)
	}
}

// TestJobListIsMemoryOnlyWhileShellNoticeRecoversOnce proves the in-memory job
// list is still dropped on restart while the background shell's completion
// notification is durably recovered exactly once (and never wakes an idle
// session or revives the process).
func TestJobListIsMemoryOnlyWhileShellNoticeRecoversOnce(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{
			ID:    "provider_call_1",
			Name:  "bash",
			Input: `{"command":"sleep 30","background":true}`,
		}}},
		fake.Step{Deltas: []string{"Started."}},
	)
	d, client := runtimeServerWithDir(t, stateDir, agent.Options{Provider: model}, shellAllowed())
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "start a job"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	_, metadata := jobToolSuccess(t, events)
	jobID := metadata["jobID"].(string)
	// Let the parent's turn finish cleanly (claim released, session idle) so
	// any post-restart execution would be caused by the shell notice itself.
	waitSessionIdle(t, client, session.ID)
	if err := d.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	for boot := 0; boot < 2; boot++ {
		restarted, restartedClient := runtimeServerWithDir(t, stateDir, agent.Options{Provider: fake.New()}, shellAllowed())
		jobsList, err := restartedClient.ListJobs(ctx, session.ID)
		if err != nil {
			t.Fatalf("ListJobs after restart %d: %v", boot, err)
		}
		if len(jobsList.Items) != 0 {
			t.Fatalf("jobs after restart %d = %+v, want memory-only list empty", boot, jobsList.Items)
		}

		// Recovery admission runs synchronously during daemon.Start; give any
		// erroneous wake a brief window to appear so we can prove none does.
		time.Sleep(150 * time.Millisecond)
		notes := 0
		execStarts := 0
		toolCallSurvived := false
		for _, envelope := range readLog(t, ctx, restartedClient, session.ID, 0) {
			if envelope.Type == protocol.EventExecutionStarted {
				execStarts++
			}
			switch envelope.Type {
			case protocol.EventMessageCreated:
				created, ok := decodeEvent(t, envelope).(*protocol.MessageCreatedData)
				if ok && strings.HasPrefix(created.Text, `<shell id="`+jobID+`" state="cancelled"`) {
					notes++
				}
			case protocol.EventToolSuccess:
				success, ok := decodeEvent(t, envelope).(*protocol.ToolSuccessData)
				if !ok {
					continue
				}
				var survived map[string]any
				if err := json.Unmarshal(success.Metadata, &survived); err == nil && survived["jobID"] == jobID {
					toolCallSurvived = true
				}
			}
		}
		if !toolCallSurvived {
			t.Fatal("the completed background tool call did not survive the restart")
		}
		if notes != 1 {
			t.Fatalf("boot %d cancelled shell completion notes = %d, want exactly 1", boot, notes)
		}
		if execStarts != 1 {
			t.Fatalf("boot %d execution.started = %d, want still 1 (shell notice resume:false and turn already done)", boot, execStarts)
		}
		if err := restarted.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown restarted server %d: %v", boot, err)
		}
	}
}

// A background shell that hits its timeout emits a tool success at start, then
// settles the job completed (timedOut=true) and delivers one completed <shell>
// note carrying the partial tail — never an error note (#18).
func TestBackgroundShellTimeoutSettlesCompletedAndNotifiesOnce(t *testing.T) {
	t.Parallel()
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{
			ID:    "provider_call_timeout",
			Name:  "bash",
			Input: `{"command":"printf 'bg-partial\\n'; sleep 30","background":true,"timeout":150}`,
		}}},
		fake.Step{Deltas: []string{"Started."}},
		fake.Step{Deltas: []string{"Completion noted."}},
	)
	_, client := runtimeServerWith(t, agent.Options{Provider: model}, shellAllowed())
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "start a timing-out job"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	_, metadata := jobToolSuccess(t, events)
	jobID := protocol.ID(metadata["jobID"].(string))

	job := waitJobCompleted(t, ctx, client, session.ID, jobID)
	if job.Status != protocol.JobStatusCompleted || !job.TimedOut {
		t.Fatalf("timed-out job = %+v, want status completed and TimedOut", job)
	}
	if !strings.Contains(job.Output, "bg-partial") {
		t.Fatalf("job output = %q, want bg-partial", job.Output)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		seen := false
		for _, envelope := range readLog(t, ctx, client, session.ID, 0) {
			if envelope.Type != protocol.EventMessageCreated {
				continue
			}
			created, ok := decodeEvent(t, envelope).(*protocol.MessageCreatedData)
			if ok && strings.Contains(created.Text, `<shell id="`+string(jobID)+`" state="completed"`) &&
				strings.Contains(created.Text, "bg-partial") {
				seen = true
			}
		}
		if seen {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed-out background shell never produced a completed notification")
		}
		time.Sleep(20 * time.Millisecond)
	}

	time.Sleep(250 * time.Millisecond)
	notes := 0
	for _, envelope := range readLog(t, ctx, client, session.ID, 0) {
		if envelope.Type != protocol.EventMessageCreated {
			continue
		}
		created, ok := decodeEvent(t, envelope).(*protocol.MessageCreatedData)
		if ok && strings.Contains(created.Text, `<shell id="`+string(jobID)+`"`) {
			notes++
			if !strings.Contains(created.Text, `state="completed"`) || strings.Contains(created.Text, `state="error"`) {
				t.Fatalf("unexpected notification text: %q", created.Text)
			}
		}
	}
	if notes != 1 {
		t.Fatalf("shell completion notes = %d, want exactly 1", notes)
	}
}
