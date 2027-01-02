package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// allowAll is a gate that authorizes every check, so these tests focus on the
// subagent runtime rather than permission policy.
type allowAll struct{}

func (allowAll) Authorize(context.Context, permission.Request) error { return nil }

// startRuntime builds a started runtime over store with a real tool runtime
// and the scripted provider.
func startRuntime(t *testing.T, store *state.Store, model provider.Provider, tweak func(*agent.Options)) *agent.Runtime {
	t.Helper()
	tools := tool.NewRuntime(tool.Options{Gate: allowAll{}})
	opts := agent.Options{
		Provider:   model,
		Tools:      tools,
		RetryDelay: func(int) time.Duration { return time.Millisecond },
	}
	if tweak != nil {
		tweak(&opts)
	}
	runtime := agent.New(store, opts)
	runtime.Start(context.Background())
	t.Cleanup(func() { _ = runtime.Shutdown(context.Background()) })
	return runtime
}

// subagentCallStep scripts a model that asks for one subagent.
func subagentCallStep(id, description, prompt string, background bool) fake.Step {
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
			Name:  "task",
			Input: string(input),
		}},
	}
}

// promptSession admits one prompt and wakes the session.
func promptSession(t *testing.T, store *state.Store, runtime *agent.Runtime, session *state.Session, text string) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: text, Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
}

// waitTerminalExecution waits until the session has a terminal execution and
// returns it.
func waitTerminalExecution(t *testing.T, store *state.Store, sessionID string) *state.Execution {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		latest, err := store.LatestExecution(ctx, sessionID)
		if err == nil && latest.Status != protocol.ExecutionStatusRunning {
			return latest
		}
		time.Sleep(5 * time.Millisecond)
	}
	var dump strings.Builder
	_ = pprof.Lookup("goroutine").WriteTo(&dump, 2)
	t.Logf("goroutine stacks at terminal-execution timeout for %s:\n%s", sessionID, dump.String())
	t.Fatalf("timed out waiting for a terminal execution in %s", sessionID)
	return nil
}

// waitDescendants waits until the session has n descendants and returns them.
func waitDescendants(t *testing.T, store *state.Store, sessionID string, n int) []string {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		ids, err := store.DescendantSessionIDs(ctx, sessionID)
		if err == nil && len(ids) == n {
			return ids
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d descendants of %s", n, sessionID)
	return nil
}

// waitActive waits until the runtime reports the session as running.
func waitActive(t *testing.T, runtime *agent.Runtime, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.Active(sessionID) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s to become active", sessionID)
}

// toolSuccess returns the decoded success fact of the named tool, searching
// the session log in order.
func toolSuccess(t *testing.T, store *state.Store, sessionID, name string) *protocol.ToolSuccessData {
	t.Helper()
	events, err := store.ReadEvents(context.Background(), sessionID, 0, 1<<62, 1<<20)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	for _, event := range events {
		if event.Type != protocol.EventToolSuccess {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode tool.success: %v", err)
		}
		success := data.(*protocol.ToolSuccessData)
		if success.Tool == name {
			return success
		}
	}
	t.Fatalf("no %s tool success in %s", name, sessionID)
	return nil
}

// toolFailure returns the decoded failure fact of the named tool.
func toolFailure(t *testing.T, store *state.Store, sessionID, name string) *protocol.ToolFailedData {
	t.Helper()
	events, err := store.ReadEvents(context.Background(), sessionID, 0, 1<<62, 1<<20)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	for _, event := range events {
		if event.Type != protocol.EventToolFailed {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode tool.failed: %v", err)
		}
		failure := data.(*protocol.ToolFailedData)
		if failure.Tool == name {
			return failure
		}
	}
	t.Fatalf("no %s tool failure in %s", name, sessionID)
	return nil
}

func successText(success *protocol.ToolSuccessData) string {
	var text strings.Builder
	for _, part := range success.Content {
		if part.Type == "text" {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

func TestForegroundSubagentRunsAsAChildSession(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, workspace, session := openStore(t)
	model := fake.New(
		subagentCallStep("provider_call_1", "inspect the repo", "Find the answer.", false),
		fake.Step{Deltas: []string{"The answer is 42."}},
		fake.Step{Deltas: []string{"The child said 42."}},
	)
	runtime := startRuntime(t, store, model, nil)
	promptSession(t, store, runtime, session, "delegate this")

	parentExecution := waitTerminalExecution(t, store, session.ID)
	if parentExecution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("parent execution = %+v, want succeeded", parentExecution)
	}

	children, err := store.DescendantSessionIDs(ctx, session.ID)
	if err != nil {
		t.Fatalf("DescendantSessionIDs: %v", err)
	}
	if len(children) != 1 {
		t.Fatalf("children = %v, want one child session", children)
	}
	child, err := store.GetSession(ctx, children[0])
	if err != nil {
		t.Fatalf("GetSession child: %v", err)
	}
	if child.ParentID != session.ID || child.Depth != 1 || child.WorkspaceID != workspace.ID {
		t.Errorf("child = %+v, want a depth-1 child in the parent's workspace", child)
	}
	if child.Directory != session.Directory || child.Title != "inspect the repo" {
		t.Errorf("child = directory %q title %q, want the parent's directory and the description", child.Directory, child.Title)
	}

	success := toolSuccess(t, store, session.ID, "task")
	text := successText(success)
	if !strings.Contains(text, `state="completed"`) || !strings.Contains(text, "The answer is 42.") {
		t.Errorf("parent tool result = %q, want the child's result", text)
	}
	var metadata struct {
		SessionID string `json:"sessionID"`
		State     string `json:"state"`
	}
	if err := json.Unmarshal(success.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata.SessionID != child.ID || metadata.State != "completed" {
		t.Errorf("metadata = %+v, want the child session and completed state", metadata)
	}

	childMessages, err := store.ListMessages(ctx, child.ID)
	if err != nil {
		t.Fatalf("ListMessages child: %v", err)
	}
	if len(childMessages) != 2 || childMessages[1].Text != "The answer is 42." {
		t.Errorf("child messages = %+v, want the prompt and the child's answer", childMessages)
	}
	if childMessages[0].Text != "Find the answer." {
		t.Errorf("child prompt = %q, want only the task prompt", childMessages[0].Text)
	}
	if got := model.Calls(); got != 3 {
		t.Errorf("provider calls = %d, want the parent, the child, and the parent's follow-up", got)
	}
	if parent, err := store.GetSession(ctx, session.ID); err != nil || parent.Status != state.StatusIdle {
		t.Errorf("parent = %+v (%v), want idle after the turn", parent, err)
	}
}

func TestChildSubagentFailsWithDepthExceeded(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	model := fake.New(
		subagentCallStep("provider_call_1", "child", "Do the work.", false),
		subagentCallStep("provider_call_2", "grandchild", "Do more.", false),
		fake.Step{Deltas: []string{"No nesting here."}},
		fake.Step{Deltas: []string{"The child reported back."}},
	)
	runtime := startRuntime(t, store, model, nil)
	promptSession(t, store, runtime, session, "delegate")

	if execution := waitTerminalExecution(t, store, session.ID); execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("parent execution = %+v, want succeeded", execution)
	}
	children := waitDescendants(t, store, session.ID, 1)
	failure := toolFailure(t, store, children[0], "task")
	if failure.Error.Type != "depth_exceeded" {
		t.Errorf("child subagent failure = %+v, want depth_exceeded", failure.Error)
	}
	success := toolSuccess(t, store, session.ID, "task")
	if got := successText(success); !strings.Contains(got, "No nesting here.") {
		t.Errorf("parent result = %q, want the child's final text", got)
	}
	if ids, err := store.DescendantSessionIDs(ctx, children[0]); err != nil || len(ids) != 0 {
		t.Errorf("grandchildren = %v (%v), want none", ids, err)
	}
}

func TestBackgroundSubagentDeliversAnInboxNote(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	model := fake.New(
		fake.Step{Deltas: []string{"Background result."}},
		fake.Step{Deltas: []string{"Acknowledged."}},
	)
	runtime := startRuntime(t, store, model, nil)
	outcome, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID,
		Agent:           "general",
		Description:     "slow task",
		Prompt:          "Work in the background.",
		Background:      true,
	})
	if err != nil {
		t.Fatalf("StartSubagent: %v", err)
	}
	if outcome.State != tool.SubagentStateStarted || outcome.SessionID == "" {
		t.Fatalf("outcome = %+v, want a started child", outcome)
	}

	// The child runs, then its result arrives as a durable parent message and
	// wakes the parent.
	deadline := time.Now().Add(30 * time.Second)
	var note *state.Message
	for time.Now().Before(deadline) {
		messages, err := store.ListMessages(ctx, session.ID)
		if err != nil {
			t.Fatalf("ListMessages parent: %v", err)
		}
		for i := range messages {
			if strings.Contains(messages[i].Text, "<subagent") && strings.Contains(messages[i].Text, "Background result.") {
				note = &messages[i]
				break
			}
		}
		if note != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if note == nil {
		t.Fatal("the subagent's result never reached the parent inbox")
	}
	if note.Role != protocol.MessageRoleUser {
		t.Errorf("note role = %q, want a user message", note.Role)
	}
	if !strings.Contains(note.Text, `id="`+outcome.SessionID+`"`) || !strings.Contains(note.Text, `state="completed"`) {
		t.Errorf("note = %q, want the child session and completed state", note.Text)
	}

	// The inbox item names the child as its source.
	events, err := store.ReadEvents(ctx, session.ID, 0, 1<<62, 1<<20)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	found := false
	noticeMarked := false
	for _, event := range events {
		if event.Type != protocol.EventInboxEnqueued && event.Type != protocol.EventMessageCreated {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		if event.Type == protocol.EventInboxEnqueued {
			enqueued := data.(*protocol.InboxEnqueuedData)
			if enqueued.SourceType == "subagent" && enqueued.SourceID == outcome.SessionID {
				found = true
			}
			continue
		}
		created := data.(*protocol.MessageCreatedData)
		if created.MessageID == note.ID && created.Notice == protocol.MessageNoticeSubagentNotification &&
			created.Description == "slow task" && strings.Contains(string(created.Metadata), outcome.SessionID) {
			noticeMarked = true
		}
	}
	if !found {
		t.Error("no inbox.enqueued event names the subagent as its source")
	}
	if !noticeMarked {
		t.Error("subagent completion message.created is missing subagent_notification notice metadata")
	}
	if execution := waitTerminalExecution(t, store, session.ID); execution.Status != protocol.ExecutionStatusSucceeded {
		t.Errorf("parent execution = %+v, want the note to run a turn", execution)
	}
}

func TestSubagentFanOutLimitIsTypedAndReleases(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	release := make(chan struct{})
	model := fake.New(
		fake.Step{Hold: func(ctx context.Context) {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}},
		fake.Step{Deltas: []string{"second child done"}},
	)
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.MaxSubagentFanOut = 1
	})

	first, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "general", Description: "one", Prompt: "hold", Background: true,
	})
	if err != nil {
		t.Fatalf("first StartSubagent: %v", err)
	}
	waitDescendants(t, store, session.ID, 1)
	// The child's provider step holds until release, so it stays active while
	// the second spawn is attempted.
	waitActive(t, runtime, first.SessionID)

	_, err = runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "general", Description: "two", Prompt: "go", Background: true,
	})
	var typed *tool.Error
	if !errors.As(err, &typed) || typed.Type != "fanout_exceeded" {
		t.Fatalf("second StartSubagent error = %v, want fanout_exceeded", err)
	}

	close(release)
	waitTerminalExecution(t, store, first.SessionID)
	if _, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "general", Description: "three", Prompt: "go", Background: true,
	}); err != nil {
		t.Fatalf("StartSubagent after release: %v", err)
	}
}

func TestParentInterruptCascadesToChildren(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	model := fake.New(fake.Step{Hold: func(ctx context.Context) { <-ctx.Done() }})
	runtime := startRuntime(t, store, model, nil)

	outcome, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "general", Description: "hold", Prompt: "hold", Background: true,
	})
	if err != nil {
		t.Fatalf("StartSubagent: %v", err)
	}
	waitActive(t, runtime, outcome.SessionID)

	if runtime.Interrupt(session.ID) {
		t.Error("Interrupt reported the idle parent as active")
	}
	execution := waitTerminalExecution(t, store, outcome.SessionID)
	if execution.Status != protocol.ExecutionStatusInterrupted {
		t.Fatalf("child execution = %+v, want interrupted", execution)
	}
	// The child session and its log survive the interrupt.
	child, err := store.GetSession(ctx, outcome.SessionID)
	if err != nil {
		t.Fatalf("GetSession child after interrupt: %v", err)
	}
	if child.ParentID != session.ID {
		t.Errorf("child = %+v, want the parent link preserved", child)
	}
}

func TestInterruptedForegroundSubagentAbortsTheParentCall(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	model := fake.New(
		subagentCallStep("provider_call_1", "slow", "Wait forever.", false),
		fake.Step{Hold: func(ctx context.Context) { <-ctx.Done() }},
	)
	runtime := startRuntime(t, store, model, nil)
	promptSession(t, store, runtime, session, "delegate")

	children := waitDescendants(t, store, session.ID, 1)
	waitActive(t, runtime, children[0])
	if !runtime.Interrupt(session.ID) {
		t.Fatal("Interrupt reported the running parent as idle")
	}

	parent := waitTerminalExecution(t, store, session.ID)
	if parent.Status != protocol.ExecutionStatusInterrupted {
		t.Fatalf("parent execution = %+v, want interrupted", parent)
	}
	child := waitTerminalExecution(t, store, children[0])
	if child.Status != protocol.ExecutionStatusInterrupted {
		t.Fatalf("child execution = %+v, want interrupted", child)
	}
	if failure := toolFailure(t, store, session.ID, "task"); failure.Error.Type != "aborted" {
		t.Errorf("parent subagent failure = %+v, want aborted", failure.Error)
	}
}

// subagentCallStepWithModel scripts a subagent call carrying a model override.
func subagentCallStepWithModel(id, description, prompt, model string) fake.Step {
	input, err := json.Marshal(map[string]any{
		"agent":       "general",
		"description": description,
		"prompt":      prompt,
		"background":  false,
		"model":       model,
	})
	if err != nil {
		panic(err)
	}
	return fake.Step{
		Deltas:    []string{"Delegating."},
		ToolCalls: []provider.ToolCall{{ID: id, Name: "task", Input: string(input)}},
	}
}

// TestSubagentModelOverrideReachesTheChildRequest proves a spawn stores the
// override on the child and the child's turn requests it.
func TestSubagentModelOverrideReachesTheChildRequest(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	model := fake.New(
		subagentCallStepWithModel("provider_call_1", "fast child", "Find the answer.", "p/child#fast"),
		fake.Step{Deltas: []string{"The answer is 42."}},
		fake.Step{Deltas: []string{"The child said 42."}},
	)
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.SystemPrompt = func(ctx context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
			target, err := store.GetSession(ctx, turn.SessionID)
			if err != nil {
				return nil, err
			}
			pinned := "p/parent"
			if target.ParentID != "" {
				pinned = target.Model
			}
			return &agent.TurnContext{Model: pinned}, nil
		}
	})
	promptSession(t, store, runtime, session, "delegate this")
	if execution := waitTerminalExecution(t, store, session.ID); execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("parent execution = %+v", execution)
	}
	children, err := store.DescendantSessionIDs(ctx, session.ID)
	if err != nil || len(children) != 1 {
		t.Fatalf("children = %v (%v)", children, err)
	}
	child, err := store.GetSession(ctx, children[0])
	if err != nil {
		t.Fatalf("GetSession child: %v", err)
	}
	if child.Model != "p/child#fast" || !child.ModelOverride {
		t.Errorf("child = %+v, want the durable override", child)
	}
	var sawChild bool
	for _, request := range model.Requests() {
		if request.Model == "p/child#fast" {
			sawChild = true
		}
	}
	if !sawChild {
		t.Errorf("provider requests = %+v, want the child's override", model.Requests())
	}
}
