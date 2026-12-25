package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// subagentStep scripts a model that asks for one subagent.
func subagentStep(id, description, prompt string, background bool) fake.Step {
	input, err := json.Marshal(map[string]any{
		"agent":       "general",
		"description": description,
		"prompt":      prompt,
		"background":  background,
	})
	if err != nil {
		panic(err)
	}
	return fake.Step{
		Deltas: []string{"Delegating."},
		ToolCalls: []provider.ToolCall{{
			ID:    id,
			Name:  "subagent",
			Input: string(input),
		}},
	}
}

// shellStep scripts a model that asks for one shell command.
func shellStep(id, command string) fake.Step {
	input, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		panic(err)
	}
	return fake.Step{
		Deltas:    []string{"Running it."},
		ToolCalls: []provider.ToolCall{{ID: id, Name: "shell", Input: string(input)}},
	}
}

// waitSessionIdle waits until the session's execution is terminal and returns
// the sync read. A timeout dumps the live session and recent event facts so
// a stuck subagent turn reports why it is stuck, not only where it stalled.
func waitSessionIdle(t *testing.T, client *sdk.Client, id protocol.ID) *protocol.SessionSync {
	t.Helper()
	startedAt := time.Now()
	polls := 0
	deadline := startedAt.Add(testWaitBudget)
	interval := 5 * time.Millisecond
	var lastErr error
	for time.Now().Before(deadline) {
		// Poll with the cheap one-row session read; only pay for full
		// SessionSync (multi-query transaction plus tool-event decoding) once
		// the session looks idle. Heavy SessionSync polling every 5ms churns
		// SQLite reader connections under MaxIdleConns(1) and contends on
		// modernc/libc's global allocator lock, starving the session itself.
		pollCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		session, err := client.GetSession(pollCtx, id)
		cancel()
		polls++
		if err != nil {
			lastErr = err
		} else if session.Status == protocol.SessionStatusIdle {
			syncCtx, syncCancel := context.WithTimeout(context.Background(), 5*time.Second)
			current, syncErr := client.SessionSync(syncCtx, id)
			syncCancel()
			if syncErr == nil {
				if execution, ok := current.Execution.Get(); ok && execution.Status != protocol.ExecutionStatusRunning {
					return current
				}
				lastErr = nil
			} else {
				lastErr = syncErr
			}
		} else {
			lastErr = nil
		}
		time.Sleep(interval)
		if interval < 50*time.Millisecond {
			interval *= 2
		}
	}

	// Final diagnostic snapshot after the budget: include live goroutine
	// stacks so a genuinely stuck actor is diagnosable from one failure log.
	dumpCtx, dumpCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer dumpCancel()
	current, err := client.SessionSync(dumpCtx, id)
	if err != nil {
		t.Fatalf("timed out waiting for the session to finish after %v (%d polls, last poll err=%v, final sync err: %v)",
			time.Since(startedAt), polls, lastErr, err)
	}
	type msgSummary struct {
		Role   string
		Status string
		Text   string
	}
	var msgs []msgSummary
	start := len(current.Messages) - 4
	if start < 0 {
		start = 0
	}
	for _, m := range current.Messages[start:] {
		text := m.Text
		if len(text) > 200 {
			text = text[:200]
		}
		msgs = append(msgs, msgSummary{string(m.Role), string(m.Status), text})
	}
	var eventTail []string
	events := readLog(t, dumpCtx, client, id, 0)
	if len(events) > 10 {
		events = events[len(events)-10:]
	}
	for _, env := range events {
		data := string(env.Data)
		if len(data) > 260 {
			data = data[:260]
		}
		eventTail = append(eventTail, fmt.Sprintf("%s=%s", env.Type, data))
	}
	execStatus := "none"
	if ex, ok := current.Execution.Get(); ok {
		execStatus = string(ex.Status)
	}
	var stacks strings.Builder
	_ = pprof.Lookup("goroutine").WriteTo(&stacks, 2)
	t.Logf("goroutine stacks at session-idle timeout:\n%s", stacks.String())
	t.Fatalf("timed out waiting for session %s to finish after %v (%d polls): status=%s exec=%s inbox=%+v msgs=%+v events=%v",
		id, time.Since(startedAt), polls, current.Session.Status, execStatus, current.Inbox, msgs, eventTail)
	return current
}

// waitSessionStatus waits until the session reports status.
func waitSessionStatus(t *testing.T, client *sdk.Client, id protocol.ID, status protocol.SessionStatus) {
	t.Helper()
	ctx := context.Background()
	waitFor(t, "the session to report "+string(status), func() bool {
		current, err := client.GetSession(ctx, id)
		return err == nil && current.Status == status
	})
}

// toolSuccessOf returns the decoded success fact of the named tool.
func toolSuccessOf(t *testing.T, events []protocol.EventEnvelope, name string) *protocol.ToolSuccessData {
	t.Helper()
	for _, envelope := range ofType(events, protocol.EventToolSuccess) {
		success := decodeEvent(t, envelope).(*protocol.ToolSuccessData)
		if success.Tool == name {
			return success
		}
	}
	t.Fatalf("no %s tool success in the log", name)
	return nil
}

// toolFailedOf returns the decoded failure fact of the named tool.
func toolFailedOf(t *testing.T, events []protocol.EventEnvelope, name string) *protocol.ToolFailedData {
	t.Helper()
	for _, envelope := range ofType(events, protocol.EventToolFailed) {
		failure := decodeEvent(t, envelope).(*protocol.ToolFailedData)
		if failure.Tool == name {
			return failure
		}
	}
	t.Fatalf("no %s tool failure in the log", name)
	return nil
}

// subagentChildID reads the child session ID from a subagent result.
func subagentChildID(t *testing.T, success *protocol.ToolSuccessData) protocol.ID {
	t.Helper()
	var metadata struct {
		SessionID string `json:"sessionID"`
	}
	if err := json.Unmarshal(success.Metadata, &metadata); err != nil {
		t.Fatalf("subagent metadata: %v", err)
	}
	if metadata.SessionID == "" {
		t.Fatal("subagent metadata has no session ID")
	}
	return protocol.ID(metadata.SessionID)
}

func TestSubagentRunsAsAChildSessionInTheTree(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	model := fake.New(
		subagentStep("provider_call_1", "inspect the repo", "Find the answer.", false),
		fake.Step{Deltas: []string{"The child answer."}},
		fake.Step{Deltas: []string{"The parent reported it."}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model})
	workspace, session := workspaceAndSession(t, client)

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "delegate this"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitSessionIdle(t, client, session.ID)

	events := readLog(t, ctx, client, session.ID, 0)
	success := toolSuccessOf(t, events, "subagent")
	if got := contentText(success.Content); !strings.Contains(got, "The child answer.") ||
		!strings.Contains(got, `state="completed"`) {
		t.Errorf("parent tool result = %q, want the child's result", got)
	}
	childID := subagentChildID(t, success)

	list, err := client.ListSessions(ctx, sdk.ListSessionsRequest{WorkspaceID: workspace.ID})
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	var child *protocol.Session
	for i := range list.Items {
		if list.Items[i].ID == childID {
			child = &list.Items[i]
		}
	}
	if child == nil {
		t.Fatalf("sessions = %+v, want the child session in the tree", list.Items)
	}
	if parentID, ok := child.ParentID.Get(); !ok || parentID != session.ID {
		t.Errorf("child parentID = %v/%v, want %s", parentID, ok, session.ID)
	}
	if depth, ok := child.Depth.Get(); !ok || depth != 1 {
		t.Errorf("child depth = %v/%v, want 1", depth, ok)
	}
	if agentID, ok := child.AgentID.Get(); !ok || agentID != "general" {
		t.Errorf("child agentID = %v/%v, want %q", agentID, ok, "general")
	}
	if child.Title != "inspect the repo" {
		t.Errorf("child title = %q, want the description", child.Title)
	}

	childSync, err := client.SessionSync(ctx, childID)
	if err != nil {
		t.Fatalf("SessionSync child: %v", err)
	}
	if childSync.Session.Status != protocol.SessionStatusIdle {
		t.Errorf("child status = %q, want idle", childSync.Session.Status)
	}
	var childText string
	for _, message := range childSync.Messages {
		if message.Role == protocol.MessageRoleAssistant {
			childText = message.Text
		}
	}
	if childText != "The child answer." {
		t.Errorf("child messages = %+v, want the child's answer", childSync.Messages)
	}

	// An interrupt cascades to the tree but leaves completed results in place.
	if err := client.Interrupt(ctx, session.ID); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	after, err := client.SessionSync(ctx, childID)
	if err != nil {
		t.Fatalf("SessionSync child after interrupt: %v", err)
	}
	found := false
	for _, message := range after.Messages {
		if message.Role == protocol.MessageRoleAssistant && message.Text == "The child answer." {
			found = true
		}
	}
	if !found {
		t.Errorf("child messages after the parent interrupt = %+v, want the completed result kept", after.Messages)
	}
}

func TestDeleteParentCascadesToARunningSubagent(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	const childPrompt = "Work in the background."
	model := fake.New(
		subagentStep("provider_call_1", "background task", childPrompt, true),
		fake.Step{Deltas: []string{"Started."}},
		fake.Step{Hold: func(ctx context.Context) { <-ctx.Done() }},
	)
	// The parent's second request and the background child's first request
	// race for the provider, so route by conversation instead of call order.
	model.Route = func(req provider.Request) int {
		for _, message := range req.Messages {
			if message.Role == provider.RoleUser && message.Text == childPrompt {
				return 2
			}
		}
		for _, message := range req.Messages {
			if message.Role == provider.RoleAssistant && len(message.ToolCalls) > 0 {
				return 1
			}
		}
		return 0
	}
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model})
	_, session := workspaceAndSession(t, client)

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "delegate in the background"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitSessionIdle(t, client, session.ID)

	events := readLog(t, ctx, client, session.ID, 0)
	childID := subagentChildID(t, toolSuccessOf(t, events, "subagent"))
	waitSessionStatus(t, client, childID, protocol.SessionStatusBusy)

	if err := client.DeleteSession(ctx, session.ID); err != nil {
		t.Fatalf("DeleteSession parent: %v", err)
	}
	if _, err := client.GetSession(ctx, childID); err == nil {
		t.Fatal("the child session survived its parent's delete")
	} else {
		var apiErr *sdk.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != 404 {
			t.Errorf("GetSession child error = %v, want 404", err)
		}
	}
}

func TestSubagentDeniedByPermissionRule(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	model := fake.New(
		subagentStep("provider_call_1", "blocked", "Do the work.", false),
		fake.Step{Deltas: []string{"I could not delegate."}},
	)
	_, client := runtimeServerWith(t, agent.Options{Provider: model}, permission.Config{
		Global: []permission.Rule{{
			Action: permission.ActionSubagent, Resource: "*", Effect: permission.Deny, Layer: permission.LayerGlobal,
		}},
	})
	workspace, session := workspaceAndSession(t, client)

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "delegate"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitSessionIdle(t, client, session.ID)

	events := readLog(t, ctx, client, session.ID, 0)
	failure := toolFailedOf(t, events, "subagent")
	if failure.Error.Type != "permission_denied" {
		t.Errorf("subagent failure = %+v, want permission_denied", failure.Error)
	}
	list, err := client.ListSessions(ctx, sdk.ListSessionsRequest{WorkspaceID: workspace.ID})
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(list.Items) != 1 {
		t.Errorf("sessions = %+v, want no child after a denied spawn", list.Items)
	}
}

func TestChildToolCallCannotExceedTheParentPermissionDecision(t *testing.T) {
	t.Parallel()
	requireAnalyzableShell(t)

	ctx := context.Background()
	model := fake.New(
		subagentStep("provider_call_1", "run a command", "Run echo.", false),
		shellStep("provider_call_2", "echo hello"),
		fake.Step{Deltas: []string{"The command was blocked."}},
		fake.Step{Deltas: []string{"The child reported the block."}},
	)
	_, client := runtimeServerWith(t, agent.Options{Provider: model}, permission.Config{
		Global: []permission.Rule{{
			Action: permission.ActionShell, Resource: "*", Effect: permission.Deny, Layer: permission.LayerGlobal,
		}},
	})
	_, session := workspaceAndSession(t, client)

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "delegate a shell call"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitSessionIdle(t, client, session.ID)

	parentEvents := readLog(t, ctx, client, session.ID, 0)
	childID := subagentChildID(t, toolSuccessOf(t, parentEvents, "subagent"))
	if got := contentText(toolSuccessOf(t, parentEvents, "subagent").Content); !strings.Contains(got, "The command was blocked.") {
		t.Errorf("parent result = %q, want the child's report", got)
	}

	childEvents := readLog(t, ctx, client, childID, 0)
	failure := toolFailedOf(t, childEvents, "shell")
	if failure.Error.Type != "permission_denied" {
		t.Errorf("child shell failure = %+v, want the denied shell rule to apply", failure.Error)
	}
	// Nothing ran: a denied shell call has no successful sibling fact.
	for _, envelope := range ofType(childEvents, protocol.EventToolSuccess) {
		success := decodeEvent(t, envelope).(*protocol.ToolSuccessData)
		if success.Tool == "shell" {
			t.Error("the child's shell call succeeded despite the deny rule")
		}
	}
}

func TestSubagentResultIsBoundedOnTheWire(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	var child strings.Builder
	for i := 0; i < 2500; i++ {
		child.WriteString("child line\n")
	}
	model := fake.New(
		subagentStep("provider_call_1", "huge", "Print a lot.", false),
		fake.Step{Deltas: []string{child.String()}},
		fake.Step{Deltas: []string{"Done."}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model})
	_, session := workspaceAndSession(t, client)

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "delegate"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitSessionIdle(t, client, session.ID)

	events := readLog(t, ctx, client, session.ID, 0)
	got := contentText(toolSuccessOf(t, events, "subagent").Content)
	if !strings.Contains(got, "[showing lines 1-2000 of 2500; full output saved to ") {
		t.Errorf("parent result is not bounded: %q", got[len(got)-200:])
	}
	if !strings.Contains(strings.ReplaceAll(got, "\\", "/"), "tool-output/") {
		t.Errorf("bounded result names no tool-output file: %q", got[len(got)-200:])
	}
}
