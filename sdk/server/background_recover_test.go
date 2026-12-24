//go:build unix

package server_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
	"github.com/ijkzen/artemis/sdk/server"
)

func startDaemonForBackgroundTest(t *testing.T, dir string, model *fake.Provider) (*daemon.Server, *sdk.Client) {
	t.Helper()
	d, err := daemon.Start(context.Background(), daemon.Options{
		StateDir:    dir,
		ConfigHome:  t.TempDir(),
		Logger:      quietLogger(),
		Agent:       agent.Options{Provider: model},
		Permissions: shellAllowed(),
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
		t.Fatalf("sdk.NewClient: %v", err)
	}
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = transport.Close()
		_ = d.Shutdown(context.Background())
	})
	return d, client
}

func messageCreatedTexts(t *testing.T, ctx context.Context, client *sdk.Client, sessionID string) []string {
	t.Helper()
	var texts []string
	for _, envelope := range readLog(t, ctx, client, protocol.ID(sessionID), 0) {
		if envelope.Type != protocol.EventMessageCreated {
			continue
		}
		if data, ok := decodeEvent(t, envelope).(*protocol.MessageCreatedData); ok {
			texts = append(texts, data.Text)
		}
	}
	return texts
}

func countTextContaining(texts []string, needle string) int {
	n := 0
	for _, text := range texts {
		if strings.Contains(text, needle) {
			n++
		}
	}
	return n
}

// Through real daemon.Start Shutdown/Start cycles: a completed-but-unnotified
// shell marker and a running background subagent with a surviving child claim
// are recovered once, permission asks are never auto-approved, and the next
// restart adds no duplicates.
func TestDaemonRestartRecoversBackgroundNoticesOnce(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	dir := t.TempDir()
	canary := filepath.Join(t.TempDir(), "permission-bypassed.txt")
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	ws, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	parent, err := store.CreateSession(ctx, ws.ID, "parent")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	child, err := store.CreateChildSession(ctx, parent.ID, "bg subtask", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	_, childItem, err := store.AdmitPrompt(ctx, child.ID,
		state.Prompt{Text: "child unique prompt marker", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt child: %v", err)
	}
	if _, err := store.AppendClaimedBatch(ctx, child.ID,
		state.EventInput{Type: protocol.EventExecutionStarted, Version: protocol.EventVersion1, Data: mustJSONRecover(t, &protocol.ExecutionStartedData{Model: "fake"})},
		state.EventInput{Type: protocol.EventInboxDelivered, Version: protocol.EventVersion1, Data: mustJSONRecover(t, &protocol.InboxDeliveredData{ItemID: childItem.ID, ExecutionID: "child-open"})},
	); err != nil {
		t.Fatalf("AppendClaimedBatch child: %v", err)
	}
	childNoteID := protocol.NewID(protocol.PrefixMessage)
	if err := store.PutBackgroundNotification(ctx, state.BackgroundNotification{
		NotificationID: childNoteID, JobID: child.ID, Kind: state.BackgroundKindSubagent,
		SessionID: parent.ID, ParentID: parent.ID, ChildID: child.ID,
		Agent: child.AgentID, Description: child.Title, Status: state.BackgroundStatusRunning,
	}); err != nil {
		t.Fatalf("Put subagent marker: %v", err)
	}

	shellNoteID := protocol.NewID(protocol.PrefixMessage)
	if err := store.PutBackgroundNotification(ctx, state.BackgroundNotification{
		NotificationID: shellNoteID, JobID: "job_done_before_restart", Kind: state.BackgroundKindShell,
		SessionID: parent.ID, Command: "go test ./...", Status: state.BackgroundStatusCompleted, Output: "pre-restart shell output",
	}); err != nil {
		t.Fatalf("Put shell marker: %v", err)
	}

	// Open shell tool call left open by a crash (no claim needed for the
	// open-fact sweep): must fail server_restarted, never auto-approve/run.
	toolMsgID := protocol.NewID(protocol.PrefixMessage)
	if _, err := store.AppendBatch(ctx, parent.ID,
		state.EventInput{Type: protocol.EventExecutionStarted, Version: protocol.EventVersion1, Data: mustJSONRecover(t, &protocol.ExecutionStartedData{Model: "fake"})},
		state.EventInput{Type: protocol.EventStepStarted, Version: protocol.EventVersion1, Data: mustJSONRecover(t, &protocol.StepStartedData{Step: 1, MessageID: toolMsgID})},
		state.EventInput{Type: protocol.EventMessageStarted, Version: protocol.EventVersion1, Data: mustJSONRecover(t, &protocol.MessageStartedData{MessageID: toolMsgID, Step: 1})},
		state.EventInput{Type: protocol.EventToolCalled, Version: protocol.EventVersion1, Data: mustJSONRecover(t, &protocol.ToolCalledData{
			ToolCallID: "call_bg_canary", Tool: "shell", MessageID: toolMsgID,
			Input: []byte(`{"command":"touch ` + canary + `"}`),
		})},
	); err != nil {
		t.Fatalf("seed open tool call: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close seed store: %v", err)
	}

	model1 := fake.New(
		fake.Step{Deltas: []string{"child recovered final answer"}},
		fake.Step{Deltas: []string{"parent processed completion"}},
	)
	model1.Route = func(req fake.Request) int {
		for _, m := range req.Messages {
			if strings.Contains(m.Text, "child unique prompt marker") {
				return 0
			}
		}
		return 1
	}
	d1, client1 := startDaemonForBackgroundTest(t, dir, model1)

	// Wait until both recovered notes are durable in the parent's message list.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		texts := messageCreatedTexts(t, ctx, client1, parent.ID)
		if countTextContaining(texts, "pre-restart shell output") == 1 &&
			countTextContaining(texts, "child recovered final answer") == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	texts1 := messageCreatedTexts(t, ctx, client1, parent.ID)
	if got := countTextContaining(texts1, `<shell id="job_done_before_restart" state="completed"`); got != 1 {
		t.Fatalf("recovered completed shell notes = %d, want 1 (all texts: %v)", got, texts1)
	}
	if got := countTextContaining(texts1, "child recovered final answer"); got != 1 {
		t.Fatalf("subagent completion notes = %d, want 1 (all texts: %v)", got, texts1)
	}

	// Child ran exactly once after recovery (one execution beyond none before:
	// seeded open execution was closed and one new resumed execution opened).
	childEvents := readLog(t, ctx, client1, protocol.ID(child.ID), 0)
	childExecStarts := 0
	for _, e := range childEvents {
		if e.Type == protocol.EventExecutionStarted {
			childExecStarts++
		}
	}
	if childExecStarts != 2 {
		t.Fatalf("child execution.started after first restart = %d, want 2 (crashed + resumed)", childExecStarts)
	}

	pendingPerms, err := client1.PendingPermissions(ctx, protocol.ID(parent.ID))
	if err != nil || len(pendingPerms) != 0 {
		t.Fatalf("pending permissions = %+v, %v; want none auto-approved or open", pendingPerms, err)
	}
	pendingQuestions, err := client1.PendingQuestions(ctx, protocol.ID(parent.ID))
	if err != nil || len(pendingQuestions) != 0 {
		t.Fatalf("pending questions = %+v, %v; want none", pendingQuestions, err)
	}
	openToolFailed := false
	for _, e := range readLog(t, ctx, client1, protocol.ID(parent.ID), 0) {
		if e.Type == protocol.EventToolFailed {
			if data, ok := decodeEvent(t, e).(*protocol.ToolFailedData); ok &&
				data.ToolCallID == "call_bg_canary" && data.Error.Type == "server_restarted" {
				openToolFailed = true
			}
		}
	}
	if !openToolFailed {
		t.Fatal("open tool call was not failed as server_restarted")
	}
	if _, err := os.Stat(canary); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unapproved tool side effect ran after restart: %v", err)
	}

	// Markers were cleared atomically with admission; next server boot must
	// not deliver either note again or re-run the finished child.
	if err := d1.Shutdown(ctx); err != nil {
		t.Fatalf("d1.Shutdown: %v", err)
	}
	d2, client2 := startDaemonForBackgroundTest(t, dir, fake.New())
	time.Sleep(200 * time.Millisecond)
	texts2 := messageCreatedTexts(t, ctx, client2, parent.ID)
	if got := countTextContaining(texts2, `<shell id="job_done_before_restart" state="completed"`); got != 1 {
		t.Fatalf("boot 2 shell notes = %d, want still 1", got)
	}
	if got := countTextContaining(texts2, "<subagent"); got != 1 {
		t.Fatalf("boot 2 subagent notes = %d, want still 1", got)
	}
	childEvents2 := readLog(t, ctx, client2, protocol.ID(child.ID), 0)
	childExecStarts2 := 0
	for _, e := range childEvents2 {
		if e.Type == protocol.EventExecutionStarted {
			childExecStarts2++
		}
	}
	if childExecStarts2 != childExecStarts {
		t.Fatalf("boot 2 child execution.started = %d, want unchanged %d", childExecStarts2, childExecStarts)
	}
	if err := d2.Shutdown(ctx); err != nil {
		t.Fatalf("d2.Shutdown: %v", err)
	}
}

// The embedded sdk/server.Start facade also runs shell recovery before
// serving: a persisted running shell row reports server-restarted cancelled
// with resume:false, and a second embedded start does not duplicate it.
func TestEmbeddedServerStartRecoversRunningShellNotice(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	ws, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, ws.ID, "shell owner")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	notifID := protocol.NewID(protocol.PrefixMessage)
	if err := store.PutBackgroundNotification(ctx, state.BackgroundNotification{
		NotificationID: notifID, JobID: "job_embedded_crash", Kind: state.BackgroundKindShell,
		SessionID: session.ID, Command: "npm run dev", Status: state.BackgroundStatusRunning,
	}); err != nil {
		t.Fatalf("Put shell marker: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close seed store: %v", err)
	}

	for boot := 0; boot < 2; boot++ {
		srv, err := server.Start(ctx, server.Options{
			StateDir: dir, ConfigHome: t.TempDir(), Logger: quietLogger(),
		})
		if err != nil {
			t.Fatalf("server.Start boot %d: %v", boot, err)
		}
		client, err := srv.Client()
		if err != nil {
			t.Fatalf("srv.Client: %v", err)
		}
		texts := messageCreatedTexts(t, ctx, client, session.ID)
		want := `<shell id="job_embedded_crash" state="cancelled" command="npm run dev">`
		if countTextContaining(texts, want) != 1 || countTextContaining(texts, "Command cancelled because the server restarted") != 1 {
			t.Fatalf("boot %d embedded shell note mismatch: %v", boot, texts)
		}
		for _, e := range readLog(t, ctx, client, protocol.ID(session.ID), 0) {
			if e.Type == protocol.EventExecutionStarted {
				t.Fatalf("boot %d shell resume:false notice started an execution on idle session", boot)
			}
		}
		if err := srv.Shutdown(ctx); err != nil {
			t.Fatalf("srv.Shutdown boot %d: %v", boot, err)
		}
	}
}
