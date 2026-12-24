package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// runtimeServerWith starts a daemon with an explicit permission config and
// returns it with an authenticated client over the in-memory transport.
func runtimeServerWith(t *testing.T, agentOpts agent.Options, permissions permission.Config) (*daemon.Server, *sdk.Client) {
	t.Helper()
	d, err := daemon.Start(context.Background(), daemon.Options{
		StateDir:    t.TempDir(),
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

// secondClient returns an independent client bound to the same embedded
// handler, which is how a second device would race a reply.
func secondClient(t *testing.T, d *daemon.Server) *sdk.Client {
	t.Helper()
	transport := clientkit.NewHandlerTransport(d.Handler())
	client, err := sdk.NewClient(sdk.Config{
		Transport: transport,
		Token:     sdk.StaticToken(d.LocalToken()),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = transport.Close()
	})
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return client
}

// followSession streams a session's live events into a channel.
func followSession(ctx context.Context, t *testing.T, client *sdk.Client, sessionID protocol.ID) <-chan protocol.EventEnvelope {
	t.Helper()
	sync, err := client.SessionSync(ctx, sessionID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	events := make(chan protocol.EventEnvelope, 256)
	go func() {
		defer close(events)
		for envelope, err := range client.SessionLog(ctx, sessionID, sync.Watermark, true) {
			if err != nil {
				return
			}
			select {
			case events <- envelope:
			case <-ctx.Done():
				return
			}
		}
	}()
	return events
}

// waitEvent returns the next event of type eventType, skipping others.
func waitEvent(t *testing.T, events <-chan protocol.EventEnvelope, eventType string) protocol.EventEnvelope {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case envelope, ok := <-events:
			if !ok {
				t.Fatalf("event stream closed before %s", eventType)
			}
			if envelope.Type == eventType {
				return envelope
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", eventType)
		}
	}
}

// decodeEvent decodes one known event payload.
func decodeEvent(t *testing.T, envelope protocol.EventEnvelope) protocol.EventData {
	t.Helper()
	version := protocol.EventVersion1
	if meta, ok := envelope.Durable.Get(); ok {
		version = meta.Version
	}
	data, err := protocol.DecodeEventData(envelope.Type, version, envelope.Data)
	if err != nil {
		t.Fatalf("decode %s: %v", envelope.Type, err)
	}
	return data
}

// finalMessageCompleted reads through execution.succeeded and returns the last
// message.completed before it. With concurrent tools each Step completes its
// own assistant message, so the final reply is the last completed message of
// the execution, never the first tool-calling Step's message.
func finalMessageCompleted(t *testing.T, ctx context.Context, events <-chan protocol.EventEnvelope) *protocol.MessageCompletedData {
	t.Helper()
	var last *protocol.MessageCompletedData
	for {
		select {
		case envelope, ok := <-events:
			if !ok {
				t.Fatal("event stream closed before execution.succeeded")
			}
			switch envelope.Type {
			case protocol.EventMessageCompleted:
				last = decodeEvent(t, envelope).(*protocol.MessageCompletedData)
			case protocol.EventExecutionSucceeded:
				if last == nil {
					t.Fatal("execution.succeeded arrived without message.completed")
				}
				return last
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for execution.succeeded: %v", ctx.Err())
		}
	}
}

// readToolStep scripts a model that asks for one read.
func readToolStep(path string) fake.Step {
	input, _ := json.Marshal(map[string]string{"path": path})
	return fake.Step{
		Deltas: []string{"Let me read that."},
		ToolCalls: []provider.ToolCall{{
			ID:    "provider_call_1",
			Name:  "read",
			Input: string(input),
		}},
	}
}

func contentText(parts []protocol.ToolContentPart) string {
	var text strings.Builder
	for _, part := range parts {
		if part.Type == "text" {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

// TestPromptReadApprovalResultAndFinalText is the M1 walking skeleton through
// sdk.Client against the embedded server.
func TestPromptReadApprovalResultAndFinalText(t *testing.T) {
	t.Parallel()

	workspaceDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspaceDir, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	model := fake.New(
		readToolStep(".env"),
		fake.Step{Deltas: []string{"The file contains SECRET=1."}},
	)
	d, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model})
	racer := secondClient(t, d)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	workspace, err := client.CreateWorkspace(ctx, workspaceDir)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Tool session"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	events := followSession(ctx, t, client, session.ID)

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "what is in .env?"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	called := decodeEvent(t, waitEvent(t, events, protocol.EventToolCalled)).(*protocol.ToolCalledData)
	if called.Tool != "read" || called.ToolCallID == "" {
		t.Fatalf("tool called = %+v", called)
	}

	asked := decodeEvent(t, waitEvent(t, events, protocol.EventPermissionAsked)).(*protocol.PermissionAskedData)
	request := asked.Request
	if request.Tool != "read" || request.ToolCallID != called.ToolCallID {
		t.Errorf("request = %+v, called = %+v", request, called)
	}
	if request.Reason != string(permission.ReasonSensitiveFile) {
		t.Errorf("reason = %q, want sensitive_file", request.Reason)
	}
	if request.Required {
		t.Error("request is unexpectedly required")
	}
	canonicalEnv, err := filepath.EvalSymlinks(filepath.Join(workspaceDir, ".env"))
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if len(request.Resources) != 1 || request.Resources[0].Resource != canonicalEnv {
		t.Errorf("resources = %+v, want %q", request.Resources, canonicalEnv)
	}

	pending, err := client.PendingPermissions(ctx, session.ID)
	if err != nil {
		t.Fatalf("PendingPermissions: %v", err)
	}
	if len(pending) != 1 || pending[0].ID != protocol.ID(request.ID) {
		t.Errorf("pending = %+v", pending)
	}

	// Two clients race the reply. Exactly one wins; the loser learns the
	// winning decision from the 409 details.
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, replyClient := range []*sdk.Client{client, racer} {
		wg.Add(1)
		go func(c *sdk.Client) {
			defer wg.Done()
			_, err := c.ReplyPermission(ctx, session.ID, protocol.ID(request.ID),
				sdk.PermissionReply{Decision: protocol.PermissionDecisionOnce})
			results <- err
		}(replyClient)
	}
	wg.Wait()
	close(results)
	winners, conflicts := 0, 0
	for err := range results {
		var api *sdk.APIError
		switch {
		case err == nil:
			winners++
		case errors.As(err, &api) && api.Code == "already_replied":
			conflicts++
			if api.Details["decision"] != string(permission.DecisionOnce) {
				t.Errorf("already_replied details = %+v", api.Details)
			}
		default:
			t.Errorf("unexpected reply error: %v", err)
		}
	}
	if winners != 1 || conflicts != 1 {
		t.Fatalf("winners=%d conflicts=%d, want 1 and 1", winners, conflicts)
	}

	replied := decodeEvent(t, waitEvent(t, events, protocol.EventPermissionReplied)).(*protocol.PermissionRepliedData)
	if replied.RequestID != request.ID || replied.Decision != string(permission.DecisionOnce) {
		t.Errorf("replied = %+v", replied)
	}

	success := decodeEvent(t, waitEvent(t, events, protocol.EventToolSuccess)).(*protocol.ToolSuccessData)
	if success.ToolCallID != called.ToolCallID {
		t.Errorf("success = %+v", success)
	}
	if content := contentText(success.Content); !strings.Contains(content, "1: SECRET=1") {
		t.Errorf("tool content = %q", content)
	}

	completed := finalMessageCompleted(t, ctx, events)
	if completed.Text != "The file contains SECRET=1." {
		t.Errorf("final text = %q", completed.Text)
	}

	requests := model.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	// The eleven non-Cron built-ins (including glob, grep, and patch) plus the
	// four ordinary-turn Cron tools; CronPauseSelf is only advertised during a
	// scheduled automation run.
	if len(requests[1].Tools) != 15 {
		t.Errorf("second request tools = %+v", requests[1].Tools)
	}
	foundRead := false
	for _, definition := range requests[1].Tools {
		if definition.Name == "read" {
			foundRead = true
		}
	}
	if !foundRead {
		t.Errorf("second request tools = %+v, want read", requests[1].Tools)
	}
	var toolResult string
	for _, message := range requests[1].Messages {
		if message.Role == provider.RoleTool && message.ToolCallID == "provider_call_1" {
			toolResult = message.Text
		}
	}
	if !strings.Contains(toolResult, "1: SECRET=1") {
		t.Errorf("provider tool result = %q", toolResult)
	}
}

// TestAlwaysSavesAWorkspaceRule proves an "always" reply creates a durable
// rule that satisfies the same read without another ask.
func TestAlwaysSavesAWorkspaceRule(t *testing.T) {
	t.Parallel()

	workspaceDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspaceDir, ".env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	model := fake.New(
		readToolStep(".env"),
		fake.Step{Deltas: []string{"first done"}},
		readToolStep(".env"),
		fake.Step{Deltas: []string{"second done"}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	workspace, err := client.CreateWorkspace(ctx, workspaceDir)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Tool session"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	events := followSession(ctx, t, client, session.ID)

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "read .env"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	asked := decodeEvent(t, waitEvent(t, events, protocol.EventPermissionAsked)).(*protocol.PermissionAskedData)
	reply, err := client.ReplyPermission(ctx, session.ID, protocol.ID(asked.Request.ID),
		sdk.PermissionReply{Decision: protocol.PermissionDecisionAlways})
	if err != nil {
		t.Fatalf("ReplyPermission(always): %v", err)
	}
	if len(reply.SavedRules) != 1 {
		t.Fatalf("saved rules = %+v", reply.SavedRules)
	}
	waitEvent(t, events, protocol.EventExecutionSucceeded)

	rules, err := client.SavedRules(ctx, workspace.ID)
	if err != nil {
		t.Fatalf("SavedRules: %v", err)
	}
	canonicalEnv, err := filepath.EvalSymlinks(filepath.Join(workspaceDir, ".env"))
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if len(rules) != 1 || rules[0].Action != "read" || rules[0].Resource != canonicalEnv {
		t.Fatalf("saved rules = %+v", rules)
	}

	// The second read finds no pending request: the saved rule allows it.
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "read .env again"}); err != nil {
		t.Fatalf("second Prompt: %v", err)
	}
	deadline := time.After(10 * time.Second)
	for {
		select {
		case envelope, ok := <-events:
			if !ok {
				t.Fatal("event stream closed")
			}
			if envelope.Type == protocol.EventPermissionAsked {
				t.Fatalf("a second ask was issued despite the saved rule: %+v", decodeEvent(t, envelope))
			}
			if envelope.Type == protocol.EventExecutionSucceeded {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for the second execution")
		}
	}
}

// TestUnknownToolAndInvalidInputAreFedBack proves both failures are tool
// results, not turn failures: the model still gets a next step.
func TestUnknownToolAndInvalidInputAreFedBack(t *testing.T) {
	t.Parallel()

	model := fake.New(
		fake.Step{
			Deltas: []string{"Trying tools."},
			ToolCalls: []provider.ToolCall{
				{ID: "call_unknown", Name: "does_not_exist", Input: `{}`},
				{ID: "call_bad", Name: "read", Input: `{"path":123}`},
			},
		},
		fake.Step{Deltas: []string{"I could not use those tools."}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Tool session"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "use tools"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	types := map[string]string{}
	for i := 0; i < 2; i++ {
		failed := decodeEvent(t, waitEvent(t, events, protocol.EventToolFailed)).(*protocol.ToolFailedData)
		types[failed.Tool] = failed.Error.Type
	}
	if types["does_not_exist"] != "unknown_tool" {
		t.Errorf("unknown tool failure = %q, want unknown_tool", types["does_not_exist"])
	}
	if types["read"] != "invalid_tool_input" {
		t.Errorf("read failure = %q, want invalid_tool_input", types["read"])
	}
	waitEvent(t, events, protocol.EventExecutionSucceeded)

	requests := model.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	var results []string
	for _, message := range requests[1].Messages {
		if message.Role == provider.RoleTool {
			results = append(results, message.Text)
		}
	}
	if len(results) != 2 {
		t.Fatalf("tool results = %+v", results)
	}
	if !strings.Contains(strings.Join(results, " "), "Unknown tool") {
		t.Errorf("results = %+v", results)
	}
}

// TestPolicyDeniedSendsNoRequest proves a hard-deny policy blocks a tool
// before any ask, and the model receives policy_denied as the result.
func TestPolicyDeniedSendsNoRequest(t *testing.T) {
	t.Parallel()

	workspaceDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspaceDir, ".env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	canonicalEnv, err := filepath.EvalSymlinks(filepath.Join(workspaceDir, ".env"))
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	model := fake.New(
		readToolStep(".env"),
		fake.Step{Deltas: []string{"blocked"}},
	)
	_, client := runtimeServerWith(t, agent.Options{Provider: model}, permission.Config{
		Policies: []permission.Policy{{
			Action: "tool.use", Resource: "read:" + canonicalEnv, Effect: permission.Deny,
		}},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	workspace, err := client.CreateWorkspace(ctx, workspaceDir)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Tool session"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "read .env"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	deadline := time.After(10 * time.Second)
	sawPolicyFailure := false
	for {
		select {
		case envelope, ok := <-events:
			if !ok {
				t.Fatal("event stream closed")
			}
			switch envelope.Type {
			case protocol.EventPermissionAsked:
				t.Fatal("a policy-denied call produced a permission request")
			case protocol.EventToolFailed:
				failed := decodeEvent(t, envelope).(*protocol.ToolFailedData)
				if failed.Error.Type != "policy_denied" {
					t.Fatalf("failure = %+v, want policy_denied", failed)
				}
				sawPolicyFailure = true
			case protocol.EventExecutionSucceeded:
				if !sawPolicyFailure {
					t.Fatal("execution succeeded without a policy failure")
				}
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for the execution")
		}
	}
}

// TestReplyToUnknownPermissionIsNotFound exercises the endpoint's 404.
func TestReplyToUnknownPermissionIsNotFound(t *testing.T) {
	t.Parallel()

	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: fake.New()})
	ctx := context.Background()
	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Tool session"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	_, err = client.ReplyPermission(ctx, session.ID, protocol.ID(protocol.NewID(protocol.PrefixPermission)),
		sdk.PermissionReply{Decision: protocol.PermissionDecisionOnce})
	var api *sdk.APIError
	if !errors.As(err, &api) || api.Code != "permission_not_pending" {
		t.Fatalf("ReplyPermission = %v, want permission_not_pending", err)
	}
	if api.Status != 404 {
		t.Errorf("status = %d", api.Status)
	}
}

// TestInterruptCancelsAPendingAskAndFailsTheTool proves an interrupt resolves
// the ask without a reply, fails the blocked call as aborted, and closes the
// execution as interrupted.
func TestInterruptCancelsAPendingAskAndFailsTheTool(t *testing.T) {
	t.Parallel()

	workspaceDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspaceDir, ".env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	model := fake.New(readToolStep(".env"), fake.Step{Deltas: []string{"never reached"}})
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	workspace, err := client.CreateWorkspace(ctx, workspaceDir)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Tool session"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "read .env"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	asked := decodeEvent(t, waitEvent(t, events, protocol.EventPermissionAsked)).(*protocol.PermissionAskedData)

	if err := client.Interrupt(ctx, session.ID); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}

	cancelled := decodeEvent(t, waitEvent(t, events, protocol.EventPermissionCancelled)).(*protocol.PermissionCancelledData)
	if cancelled.RequestID != asked.Request.ID || cancelled.Reason != permission.CancelInterrupted {
		t.Errorf("cancelled = %+v", cancelled)
	}
	failed := decodeEvent(t, waitEvent(t, events, protocol.EventToolFailed)).(*protocol.ToolFailedData)
	if failed.Error.Type != "aborted" {
		t.Errorf("tool failure = %+v, want aborted", failed)
	}
	interrupted := decodeEvent(t, waitEvent(t, events, protocol.EventExecutionInterrupted)).(*protocol.ExecutionInterruptedData)
	if interrupted.Reason != protocol.InterruptReasonUser {
		t.Errorf("interrupt reason = %q, want user", interrupted.Reason)
	}
	if pending, err := client.PendingPermissions(ctx, session.ID); err != nil || len(pending) != 0 {
		t.Errorf("pending after interrupt = %+v, %v; want none", pending, err)
	}
}

// A plan session asks before every shell call: the profile's `shell * ask`
// rides the tool call's permission request, so the gate asks where the
// server-wide configuration would have allowed the command.
func TestPlanAgentAsksForEveryShellCall(t *testing.T) {
	t.Parallel()
	requireAnalyzableShell(t)

	model := fake.New(
		shellStep("call_plan_shell", "git status"),
		fake.Step{Deltas: []string{"Understood; the plan needs no commands."}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Tool session"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := client.API().UpdateSession(ctx, &protocol.UpdateSessionRequest{
		Agent: protocol.NewOptString("plan"),
	}, protocol.UpdateSessionParams{ID: session.ID}); err != nil {
		t.Fatalf("select the plan agent: %v", err)
	}
	events := followSession(ctx, t, client, session.ID)

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "check the repository status"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	asked := decodeEvent(t, waitEvent(t, events, protocol.EventPermissionAsked)).(*protocol.PermissionAskedData)
	if asked.Request.Tool != "shell" {
		t.Errorf("the ask is for %q, want shell", asked.Request.Tool)
	}
	if asked.Request.Reason != string(permission.ReasonRule) {
		t.Errorf("reason = %q, want rule", asked.Request.Reason)
	}
	if asked.Request.Required {
		t.Error("the plan ask is unexpectedly required")
	}

	if _, err := client.ReplyPermission(ctx, session.ID, protocol.ID(asked.Request.ID),
		sdk.PermissionReply{Decision: protocol.PermissionDecisionReject,
			Message: "no commands while planning"}); err != nil {
		t.Fatalf("ReplyPermission: %v", err)
	}

	waitSessionIdle(t, client, session.ID)
	failure := toolFailedOf(t, readLog(t, ctx, client, session.ID, 0), "shell")
	if !strings.Contains(failure.Error.Message, "no commands while planning") {
		t.Errorf("the rejected shell did not carry the feedback: %+v", failure)
	}
}
