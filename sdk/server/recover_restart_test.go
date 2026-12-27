package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
	"github.com/ijkzen/artemis/sdk/server"
)

// server.Start (the embedded facade over daemon.Start) auto-resumes claimed
// root turns after reconciling leftover facts. With no provider configured the
// resumed turn reaches the model step and fails provider_unavailable on the
// NEW execution, proving recovery actually resumed and released the claim.
func TestEmbeddedServerStartAutoResumesClaimedTurn(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	canaryDir := t.TempDir()
	canaryFile := filepath.Join(canaryDir, "unapproved-command-ran.txt")

	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, canaryDir)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "embedded recovery")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	_, item, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "resume through embedded server.Start", Delivery: protocol.InboxDeliveryQueue},
		state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	messageID := protocol.NewID(protocol.PrefixMessage)
	seedInput, err := json.Marshal(map[string]string{"command": "touch " + canaryFile})
	if err != nil {
		t.Fatalf("encode shell input: %v", err)
	}
	inputJSON := json.RawMessage(seedInput)
	if _, err := store.AppendClaimedBatch(ctx, session.ID,
		state.EventInput{Type: protocol.EventExecutionStarted, Version: protocol.EventVersion1, Data: mustJSONRecover(t, &protocol.ExecutionStartedData{Model: "fake"})},
		state.EventInput{Type: protocol.EventInboxDelivered, Version: protocol.EventVersion1, Data: mustJSONRecover(t, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: "seed"})},
		state.EventInput{Type: protocol.EventStepStarted, Version: protocol.EventVersion1, Data: mustJSONRecover(t, &protocol.StepStartedData{Step: 1, MessageID: messageID})},
		state.EventInput{Type: protocol.EventMessageStarted, Version: protocol.EventVersion1, Data: mustJSONRecover(t, &protocol.MessageStartedData{MessageID: messageID, Step: 1})},
		state.EventInput{Type: protocol.EventToolCalled, Version: protocol.EventVersion1, Data: mustJSONRecover(t, &protocol.ToolCalledData{
			ToolCallID: "call_unapproved", Tool: "shell", Input: inputJSON, MessageID: messageID,
		})},
	); err != nil {
		t.Fatalf("seed claimed crash batch: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close seed store: %v", err)
	}

	srv, err := server.Start(ctx, server.Options{
		StateDir: dir, ConfigHome: t.TempDir(), Logger: quietLogger(),
	})
	if err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()
	client, err := srv.Client()
	if err != nil {
		t.Fatalf("srv.Client: %v", err)
	}

	// Pending asks are never auto-approved after restart, and the open shell
	// call was closed as server_restarted without running its command.
	pending, err := client.PendingPermissions(ctx, protocol.ID(session.ID))
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending permissions after restart = %+v, %v; want empty", pending, err)
	}
	questions, err := client.PendingQuestions(ctx, protocol.ID(session.ID))
	if err != nil || len(questions) != 0 {
		t.Fatalf("pending questions after restart = %+v, %v; want empty", questions, err)
	}

	ctxWait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		synced, err := client.SessionSync(ctxWait, protocol.ID(session.ID))
		if err != nil {
			t.Fatalf("SessionSync: %v", err)
		}
		if exec, ok := synced.Execution.Get(); ok &&
			exec.Status == protocol.ExecutionStatusFailed && exec.Code.Or("") == "provider_unavailable" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(canaryFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("open shell tool call side effect ran after restart: stat err = %v", err)
	}
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("srv.Shutdown: %v", err)
	}

	// Inspect durable facts directly: old execution got server_restarted, new
	// execution got failed(provider_unavailable), claim released, one inbox row.
	stored, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open after shutdown: %v", err)
	}
	defer func() { _ = stored.Close() }()
	if _, err := stored.ExecutionClaim(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("claim after resumed failure = %v, want released", err)
	}
	if open, err := stored.OpenToolCalls(ctx, session.ID); err != nil || len(open) != 0 {
		t.Fatalf("open tool calls = %+v, %v; want none", open, err)
	}
	exchanges, err := stored.ToolExchanges(ctx, session.ID)
	if err != nil || len(exchanges) != 1 || exchanges[0].Status != "error" || exchanges[0].Error.Type != "server_restarted" {
		t.Fatalf("tool exchanges = %+v, %v; want single server_restarted error", exchanges, err)
	}
	events, err := stored.ReadEvents(ctx, session.ID, 0, 1<<62, 10000)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	started, interruptedRestarted, failedUnavailable, notices := 0, 0, 0, 0
	for _, e := range events {
		switch e.Type {
		case protocol.EventExecutionStarted:
			started++
		case protocol.EventExecutionInterrupted:
			var d protocol.ExecutionInterruptedData
			_ = json.Unmarshal(e.Data, &d)
			if d.Reason == protocol.InterruptReasonServerRestarted {
				interruptedRestarted++
			}
		case protocol.EventExecutionFailed:
			var d protocol.ExecutionFailedData
			_ = json.Unmarshal(e.Data, &d)
			if d.Code == "provider_unavailable" {
				failedUnavailable++
			}
		case protocol.EventMessageCreated:
			var d protocol.MessageCreatedData
			_ = json.Unmarshal(e.Data, &d)
			if d.Notice == protocol.MessageNoticeRestart && d.Text == agent.ContinueAfterServerRestart {
				notices++
			}
		}
	}
	if started != 2 || interruptedRestarted != 1 || failedUnavailable != 1 || notices != 1 {
		t.Fatalf("events started=%d interruptedRestarted=%d failedUnavailable=%d notices=%d; want 2,1,1,1",
			started, interruptedRestarted, failedUnavailable, notices)
	}
	var inboxRows int
	if err := stored.Read.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM inbox_items WHERE session_id = ?`, session.ID).Scan(&inboxRows); err != nil || inboxRows != 1 {
		t.Fatalf("inbox rows = %d, %v; want 1", inboxRows, err)
	}
}

// After a real user Interrupt on a running server, a subsequent server.Start
// over the same state directory must not resume the stopped turn.
func TestEmbeddedServerStartDoesNotResumeUserStoppedTurn(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	wsRoot := t.TempDir()
	entered := make(chan struct{})
	blocking := fake.New(fake.Step{Hold: func(ctx context.Context) { close(entered); <-ctx.Done() }})

	d, err := daemon.Start(ctx, daemon.Options{
		StateDir: dir, ConfigHome: t.TempDir(), Logger: quietLogger(),
		Agent: agent.Options{Provider: blocking},
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	c1 := runtimeServerClient(t, d)
	ws, err := c1.CreateWorkspace(ctx, wsRoot)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	ses, err := c1.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: ws.ID, Title: "stopped"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := c1.Prompt(ctx, ses.ID, sdk.PromptRequest{
		Text: "stop then restart", Delivery: protocol.InboxDeliveryQueue,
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
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		synced, err := c1.SessionSync(waitCtx, ses.ID)
		if err != nil {
			t.Fatalf("SessionSync: %v", err)
		}
		if exec, ok := synced.Execution.Get(); ok &&
			exec.Status == protocol.ExecutionStatusInterrupted && exec.Reason.Or("") == protocol.InterruptReasonUser {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := d.Shutdown(ctx); err != nil {
		t.Fatalf("d.Shutdown: %v", err)
	}

	srv, err := server.Start(ctx, server.Options{
		StateDir: dir, ConfigHome: t.TempDir(), Logger: quietLogger(),
	})
	if err != nil {
		t.Fatalf("server.Start after user stop: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()
	client, err := srv.Client()
	if err != nil {
		t.Fatalf("srv.Client: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	synced, err := client.SessionSync(ctx, ses.ID)
	if err != nil {
		t.Fatalf("SessionSync after server.Start: %v", err)
	}
	exec, ok := synced.Execution.Get()
	if !ok || exec.Status != protocol.ExecutionStatusInterrupted || exec.Reason.Or("") != protocol.InterruptReasonUser {
		t.Fatalf("execution after server.Start = %+v, want still interrupted/user", exec)
	}
	for _, m := range synced.Messages {
		if m.Text == agent.ContinueAfterServerRestart {
			t.Fatal("user-stopped session received restart prompt after server.Start")
		}
	}
}

func mustJSONRecover(t *testing.T, data protocol.EventData) []byte {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal event data: %v", err)
	}
	return raw
}

func runtimeServerClient(t *testing.T, d *daemon.Server) *sdk.Client {
	t.Helper()
	transport := clientkit.NewHandlerTransport(d.Handler())
	client, err := sdk.NewClient(sdk.Config{
		Transport: transport,
		Token:     sdk.StaticToken(d.LocalToken()),
	})
	if err != nil {
		_ = transport.Close()
		t.Fatalf("sdk.NewClient: %v", err)
	}
	if err := client.Connect(context.Background()); err != nil {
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
