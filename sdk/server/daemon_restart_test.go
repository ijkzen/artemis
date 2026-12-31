package server_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

func restartDaemonSDKClient(t *testing.T, d *daemon.Server) *sdk.Client {
	t.Helper()
	ctx := context.Background()
	transport := clientkit.NewHandlerTransport(d.Handler())
	client, err := sdk.NewClient(sdk.Config{
		Transport: transport,
		Token:     sdk.StaticToken(d.LocalToken()),
	})
	if err != nil {
		_ = transport.Close()
		t.Fatalf("sdk.NewClient: %v", err)
	}
	if err := client.Connect(ctx); err != nil {
		_ = client.Close()
		_ = transport.Close()
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = transport.Close()
	})
	return client
}

func waitRestartSyncUntil(t *testing.T, c *sdk.Client, sessionID protocol.ID, pred func(*protocol.SessionSync) bool) *protocol.SessionSync {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for {
		synced, err := c.SessionSync(ctx, sessionID)
		if err != nil {
			t.Fatalf("SessionSync: %v", err)
		}
		if pred(synced) {
			return synced
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func restartLatestExecStatus(synced *protocol.SessionSync) (protocol.ExecutionStatus, protocol.ExecutionState) {
	exec, ok := synced.Execution.Get()
	if !ok {
		return "", protocol.ExecutionState{}
	}
	return exec.Status, exec
}

// A graceful Shutdown interrupts open executions with reason shutdown and
// keeps the execution claim even though no open execution row remains. The
// next daemon.Start on the same state dir auto-resumes the turn before serving
// external requests, and a second concurrent daemon.Start fails on the lock
// without touching state.
func TestDaemonGracefulShutdownRestartAutoResumesClaimedTurn(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	configHome := t.TempDir()
	wsRoot := t.TempDir()

	entered := make(chan struct{})
	firstModel := fake.New(fake.Step{
		Deltas: []string{"partial work before shutdown"},
		Hold:   func(ctx context.Context) { close(entered); <-ctx.Done() },
	})
	d1, err := daemon.Start(ctx, daemon.Options{
		StateDir: dir, ConfigHome: configHome, Logger: quietLogger(),
		Agent: agent.Options{SuppressMemoryExtraction: true, Provider: firstModel},
	})
	if err != nil {
		t.Fatalf("daemon.Start 1: %v", err)
	}
	c1 := restartDaemonSDKClient(t, d1)
	ws, err := c1.CreateWorkspace(ctx, wsRoot)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	ses, err := c1.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: ws.ID, Title: "graceful restart"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := c1.Prompt(ctx, ses.ID, sdk.PromptRequest{
		Text: "finish the migration work", Delivery: protocol.InboxDeliveryQueue,
	}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("provider stream never started")
	}
	if err := d1.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown 1: %v", err)
	}

	// Shutdown already closed the open execution row, but the claim survived.
	inspect, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open between runs: %v", err)
	}
	if _, err := inspect.ExecutionClaim(ctx, string(ses.ID)); err != nil {
		t.Fatalf("claim after graceful shutdown = %v, want kept", err)
	}
	if open, err := inspect.OpenExecutions(ctx); err != nil || len(open) != 0 {
		t.Fatalf("open executions after graceful shutdown = %+v, %v; want none", open, err)
	}
	if err := inspect.Close(); err != nil {
		t.Fatalf("Close inspect store: %v", err)
	}

	secondModel := fake.New(fake.Step{Deltas: []string{"done after graceful restart"}})
	d2, err := daemon.Start(ctx, daemon.Options{
		StateDir: dir, ConfigHome: t.TempDir(), Logger: quietLogger(),
		Agent: agent.Options{SuppressMemoryExtraction: true, Provider: secondModel}, // call count covers resumed turn only
	})
	if err != nil {
		t.Fatalf("daemon.Start 2: %v", err)
	}
	defer func() { _ = d2.Shutdown(context.Background()) }()
	c2 := restartDaemonSDKClient(t, d2)

	synced := waitRestartSyncUntil(t, c2, ses.ID, func(s *protocol.SessionSync) bool {
		status, _ := restartLatestExecStatus(s)
		if status != protocol.ExecutionStatusSucceeded {
			return false
		}
		for _, m := range s.Messages {
			if m.Text == "done after graceful restart" {
				return true
			}
		}
		return false
	})
	userPrompts, notices, doneTexts := 0, 0, 0
	for _, m := range synced.Messages {
		switch m.Text {
		case "finish the migration work":
			userPrompts++
		case agent.ContinueAfterServerRestart:
			notices++
		case "done after graceful restart":
			doneTexts++
		}
	}
	if userPrompts != 1 || notices != 1 || doneTexts != 1 {
		t.Fatalf("messages prompt=%d notice=%d done=%d; want 1 each", userPrompts, notices, doneTexts)
	}
	if secondModel.Calls() != 1 {
		t.Fatalf("second model calls = %d, want 1", secondModel.Calls())
	}
	reqMsgs := secondModel.Requests()[0].Messages
	lastUser := ""
	userPromptSeen, partialSeen := 0, 0
	for _, m := range reqMsgs {
		if m.Role == "user" {
			lastUser = m.Text
		}
		if m.Text == "finish the migration work" {
			userPromptSeen++
		}
		if m.Text == "partial work before shutdown" {
			partialSeen++
		}
	}
	if lastUser != agent.ContinueAfterServerRestart || userPromptSeen != 1 || partialSeen != 1 {
		t.Fatalf("resumed model context lastUser=%q userPrompt=%d partial=%d; messages=%+v",
			lastUser, userPromptSeen, partialSeen, reqMsgs)
	}

	// A competing second daemon.Start on the same state directory fails on the
	// exclusive lock and never runs a second recovery sweep.
	started := time.Now()
	d3, err := daemon.Start(ctx, daemon.Options{
		StateDir: dir, ConfigHome: t.TempDir(), Logger: quietLogger(),
		Agent: agent.Options{Provider: fake.New()},
	})
	if err == nil {
		_ = d3.Shutdown(context.Background())
		t.Fatal("second daemon.Start succeeded on a locked state directory")
	}
	if !errors.Is(err, state.ErrLocked) {
		t.Fatalf("second daemon.Start error = %v, want ErrLocked (after %v)", err, time.Since(started))
	}
	after, err := c2.SessionSync(ctx, ses.ID)
	if err != nil || len(after.Messages) != len(synced.Messages) || secondModel.Calls() != 1 {
		t.Fatalf("competing start changed messages or model calls: len %d -> %d, calls %d, err %v",
			len(synced.Messages), len(after.Messages), secondModel.Calls(), err)
	}
}

// A user deliberate stop over the HTTP interrupt endpoint releases the claim
// and pauses the queue; restarting the daemon never auto-resumes it.
func TestDaemonUserStopNeverAutoResumesAcrossRestart(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	configHome := t.TempDir()
	wsRoot := t.TempDir()

	entered := make(chan struct{})
	blocking := fake.New(fake.Step{Hold: func(ctx context.Context) { close(entered); <-ctx.Done() }})
	d1, err := daemon.Start(ctx, daemon.Options{
		StateDir: dir, ConfigHome: configHome, Logger: quietLogger(),
		Agent: agent.Options{Provider: blocking},
	})
	if err != nil {
		t.Fatalf("daemon.Start 1: %v", err)
	}
	c1 := restartDaemonSDKClient(t, d1)
	ws, err := c1.CreateWorkspace(ctx, wsRoot)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	ses, err := c1.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: ws.ID, Title: "user stop"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := c1.Prompt(ctx, ses.ID, sdk.PromptRequest{
		Text: "do not auto resume me", Delivery: protocol.InboxDeliveryQueue,
	}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("provider never started")
	}
	if err := c1.Interrupt(ctx, ses.ID); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	waitRestartSyncUntil(t, c1, ses.ID, func(s *protocol.SessionSync) bool {
		status, exec := restartLatestExecStatus(s)
		return status == protocol.ExecutionStatusInterrupted && exec.Reason.Or("") == protocol.InterruptReasonUser
	})
	if err := d1.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown 1: %v", err)
	}

	inspect, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	if _, err := inspect.ExecutionClaim(ctx, string(ses.ID)); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("claim after user stop = %v, want released", err)
	}
	_ = inspect.Close()

	restartedModel := fake.New(fake.Step{Deltas: []string{"must not run"}})
	d2, err := daemon.Start(ctx, daemon.Options{
		StateDir: dir, ConfigHome: t.TempDir(), Logger: quietLogger(),
		Agent: agent.Options{Provider: restartedModel},
	})
	if err != nil {
		t.Fatalf("daemon.Start 2: %v", err)
	}
	defer func() { _ = d2.Shutdown(context.Background()) }()
	c2 := restartDaemonSDKClient(t, d2)
	time.Sleep(300 * time.Millisecond)
	synced, err := c2.SessionSync(ctx, ses.ID)
	if err != nil {
		t.Fatalf("SessionSync after restart: %v", err)
	}
	if restartedModel.Calls() != 0 {
		t.Fatalf("provider called %d times after user-stopped turn restart, want 0", restartedModel.Calls())
	}
	for _, m := range synced.Messages {
		if m.Text == agent.ContinueAfterServerRestart {
			t.Fatal("user-stopped session got a restart prompt")
		}
	}
}

// TestDaemonCrashKillHelperProcess is spawned as a separate OS process by
// TestDaemonSIGKILLCrashRestartAutoResumes and killed with SIGKILL while a turn
// is streaming, leaving an unclosed execution, streaming message, and claim.
func TestDaemonCrashKillHelperProcess(t *testing.T) {
	dir := os.Getenv("ARTEMIS_CRASH_HELPER_STATE")
	if dir == "" {
		t.Skip("helper process only")
	}
	configHome := os.Getenv("ARTEMIS_CRASH_HELPER_CONFIG")
	wsRoot := os.Getenv("ARTEMIS_CRASH_HELPER_WS")
	ctx := context.Background()
	entered := make(chan struct{})
	d, err := daemon.Start(ctx, daemon.Options{
		StateDir: dir, ConfigHome: configHome, Logger: quietLogger(),
		Agent: agent.Options{Provider: fake.New(fake.Step{
			Deltas: []string{"partial output before SIGKILL"},
			Hold:   func(ctx context.Context) { close(entered); <-ctx.Done() },
		})},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper daemon.Start: %v\n", err)
		os.Exit(2)
	}
	transport := clientkit.NewHandlerTransport(d.Handler())
	client, err := sdk.NewClient(sdk.Config{Transport: transport, Token: sdk.StaticToken(d.LocalToken())})
	if err != nil {
		os.Exit(3)
	}
	if err := client.Connect(ctx); err != nil {
		os.Exit(4)
	}
	ws, err := client.CreateWorkspace(ctx, wsRoot)
	if err != nil {
		os.Exit(5)
	}
	ses, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: ws.ID, Title: "sigkill child"})
	if err != nil {
		os.Exit(6)
	}
	if _, err := client.Prompt(ctx, ses.ID, sdk.PromptRequest{
		Text: "durable work interrupted by SIGKILL", Delivery: protocol.InboxDeliveryQueue,
	}); err != nil {
		os.Exit(7)
	}
	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		os.Exit(8)
	}
	// execution.started, the claim, and message.started are all durable before
	// Provider.Stream is entered, so READY guarantees an open execution on disk.
	fmt.Printf("CRASH_HELPER_READY %s\n", ses.ID)
	select {}
}

// A real SIGKILL (no teardown hooks run) leaves an open execution and a live
// claim. The next daemon.Start takes the released flock, closes the orphan
// execution once as server_restarted, and resumes the turn automatically.
func TestDaemonSIGKILLCrashRestartAutoResumes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestDaemonCrashKillHelperProcess$")
	cmd.Env = append(os.Environ(),
		"ARTEMIS_CRASH_HELPER_STATE="+dir,
		"ARTEMIS_CRASH_HELPER_CONFIG="+t.TempDir(),
		"ARTEMIS_CRASH_HELPER_WS="+t.TempDir(),
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper process: %v", err)
	}
	defer func() { _ = cmd.Process.Kill() }()

	readyCh := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "CRASH_HELPER_READY ") {
				readyCh <- strings.TrimSpace(strings.TrimPrefix(line, "CRASH_HELPER_READY "))
				return
			}
		}
		readyCh <- ""
	}()
	var sessionID string
	select {
	case sessionID = <-readyCh:
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for crash helper READY")
	}
	if sessionID == "" {
		_ = cmd.Wait()
		t.Fatal("crash helper exited before READY")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL helper: %v", err)
	}
	_ = cmd.Wait()

	// Crash signature on disk: claim + open execution row + streaming message.
	crashed, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open after SIGKILL: %v", err)
	}
	if _, err := crashed.ExecutionClaim(ctx, sessionID); err != nil {
		t.Fatalf("claim after SIGKILL = %v, want present", err)
	}
	if open, err := crashed.OpenExecutions(ctx); err != nil || len(open) != 1 {
		t.Fatalf("open executions after SIGKILL = %+v, %v; want 1", open, err)
	}
	if streaming, err := crashed.StreamingMessages(ctx); err != nil || len(streaming) != 1 {
		t.Fatalf("streaming messages after SIGKILL = %+v, %v; want 1", streaming, err)
	}
	_ = crashed.Close()

	restartedModel := fake.New(fake.Step{Deltas: []string{"resumed and completed after SIGKILL"}})
	d2, err := daemon.Start(ctx, daemon.Options{
		StateDir: dir, ConfigHome: t.TempDir(), Logger: quietLogger(),
		Agent: agent.Options{Provider: restartedModel},
	})
	if err != nil {
		t.Fatalf("daemon.Start after SIGKILL: %v", err)
	}
	c2 := restartDaemonSDKClient(t, d2)
	waitRestartSyncUntil(t, c2, protocol.ID(sessionID), func(s *protocol.SessionSync) bool {
		status, _ := restartLatestExecStatus(s)
		if status != protocol.ExecutionStatusSucceeded {
			return false
		}
		for _, m := range s.Messages {
			if m.Text == "resumed and completed after SIGKILL" {
				return true
			}
		}
		return false
	})
	if err := d2.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown 2: %v", err)
	}

	// Exactly one user prompt, one recovery prompt, one consumed inbox row, and
	// one terminal per execution across the server_restarted boundary.
	stored, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open final: %v", err)
	}
	defer func() { _ = stored.Close() }()
	events, err := stored.ReadEvents(ctx, sessionID, 0, 1<<62, 10000)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	startedCount, succeededCount, interruptedRestarted, inboxEnqueued, noticeCreated := 0, 0, 0, 0, 0
	for _, e := range events {
		switch e.Type {
		case protocol.EventExecutionStarted:
			startedCount++
		case protocol.EventExecutionSucceeded:
			succeededCount++
		case protocol.EventExecutionInterrupted:
			var data protocol.ExecutionInterruptedData
			if err := json.Unmarshal(e.Data, &data); err != nil {
				t.Fatalf("decode interrupted: %v", err)
			}
			if data.Reason == protocol.InterruptReasonServerRestarted {
				interruptedRestarted++
			}
		case protocol.EventInboxEnqueued:
			inboxEnqueued++
		case protocol.EventMessageCreated:
			var data protocol.MessageCreatedData
			if err := json.Unmarshal(e.Data, &data); err != nil {
				t.Fatalf("decode message.created: %v", err)
			}
			if data.Notice == protocol.MessageNoticeRestart {
				noticeCreated++
			}
		}
	}
	if startedCount != 2 || succeededCount != 1 || interruptedRestarted != 1 {
		t.Fatalf("executions events started=%d succeeded=%d interrupted(server_restarted)=%d; want 2,1,1", startedCount, succeededCount, interruptedRestarted)
	}
	if inboxEnqueued != 1 || noticeCreated != 1 {
		t.Fatalf("inbox.enqueued=%d notice.created=%d; want 1,1", inboxEnqueued, noticeCreated)
	}
	if _, err := stored.ExecutionClaim(ctx, sessionID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("claim after resumed SIGKILL turn succeeded = %v, want released", err)
	}
}
