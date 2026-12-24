package agent_test

import (
	"context"
	"time"

	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/automation"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

func startCronRuntime(t *testing.T, store *state.Store, model provider.Provider,
	service *automation.Service, turnModel string) *agent.Runtime {
	t.Helper()
	tools := tool.NewRuntime(tool.Options{Gate: allowAll{}, Automations: service})
	runtime := agent.New(store, agent.Options{
		Provider: model,
		Tools:    tools,
		SystemPrompt: func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{Model: turnModel}, nil
		},
		RetryDelay: func(int) time.Duration { return time.Millisecond },
	})
	runtime.Start(context.Background())
	t.Cleanup(func() { _ = runtime.Shutdown(context.Background()) })
	return runtime
}

func toolNames(definitions []provider.ToolDefinition) map[string]bool {
	names := make(map[string]bool, len(definitions))
	for _, definition := range definitions {
		names[definition.Name] = true
	}
	return names
}

// A scheduled run advertises read and self-pause tools only: mutation tools
// are hidden from the provider, direct calls are rejected with
// permission_denied, and CronPauseSelf pauses the run's own task.
func TestAutomationTurnHidesMutationsAndPausesSelf(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, session := newCompactionSession(t)
	service := automation.New(store, nil, automation.Options{})
	task, err := service.Create(ctx, automation.CreateInput{
		WorkspaceID: session.WorkspaceID, Title: "Watched", Prompt: "Check",
		CronExpr: "0 9 * * *", Recurring: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	runID := protocol.AutomationRunID(task.ID, 1_730_000_000_000)
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{
			{ID: "call_create", Name: tool.CronCreateName,
				Input: `{"cron":"0 9 * * *","prompt":"Recursive","title":"Recursive"}`},
			{ID: "call_pause", Name: tool.CronPauseSelfName, Input: `{}`},
		}},
		fake.Step{Deltas: []string{"The stop condition was met."}},
	)
	runtime := startCronRuntime(t, store, model, service, "anthropic/claude-test")
	message, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text:     "Check the condition",
		Delivery: protocol.InboxDeliveryQueue,
		Source:   state.InboxSource{Type: state.InboxSourceAutomation, ID: runID},
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded despite the rejected mutation call", execution)
	}

	requests := model.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want two steps", len(requests))
	}
	advertised := toolNames(requests[0].Tools)
	for _, name := range []string{tool.CronCreateName, tool.CronUpdateName, tool.CronDeleteName} {
		if advertised[name] {
			t.Errorf("automation turn advertised mutation tool %s", name)
		}
	}
	if !advertised[tool.CronListName] {
		t.Errorf("automation turn lacks CronList: %v", advertised)
	}
	if !advertised[tool.CronPauseSelfName] {
		t.Errorf("automation turn lacks CronPauseSelf: %v", advertised)
	}

	failure := toolFailure(t, store, session.ID, tool.CronCreateName)
	if failure.Error.Type != "permission_denied" ||
		failure.Error.Message != "CronCreate is not allowed while running a scheduled automation." {
		t.Errorf("CronCreate failure = %+v", failure.Error)
	}
	paused, err := service.Get(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if paused.LifecycleStatus != state.AutomationPaused || paused.Enabled {
		t.Errorf("task after CronPauseSelf = %+v, want paused", paused)
	}
	if list, err := service.List(ctx); err != nil || len(list) != 1 {
		t.Errorf("tasks after automation turn = %+v, %v; want only the original task", list, err)
	}

	// The user message carries the automation source marker for the transcript.
	stored, err := store.GetMessage(ctx, message.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Source != protocol.AutomationMessageSourcePrefix+runID {
		t.Errorf("message source = %q, want %q", stored.Source, protocol.AutomationMessageSourcePrefix+runID)
	}
}

// An ordinary turn advertises the mutation tools, hides CronPauseSelf, passes
// the session's model into CronCreate, and binds the created task to the
// conversation with its title frozen.
func TestOrdinaryTurnCreatesBoundTaskWithSessionModel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, session := newCompactionSession(t)
	service := automation.New(store, nil, automation.Options{})
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{ID: "call_create", Name: tool.CronCreateName,
			Input: `{"cron":"0 9 * * *","prompt":"Summarize","title":"Daily digest"}`}}},
		fake.Step{ToolCalls: []provider.ToolCall{{ID: "call_pause", Name: tool.CronPauseSelfName, Input: `{}`}}},
		fake.Step{Deltas: []string{"Created."}},
	)
	runtime := startCronRuntime(t, store, model, service, "anthropic/claude-test")
	promptSession(t, store, runtime, session, "Schedule a daily digest")
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}
	requests := model.Requests()
	if len(requests) != 3 {
		t.Fatalf("provider requests = %d, want three steps", len(requests))
	}
	advertised := toolNames(requests[0].Tools)
	for _, name := range []string{tool.CronCreateName, tool.CronUpdateName, tool.CronDeleteName, tool.CronListName} {
		if !advertised[name] {
			t.Errorf("ordinary turn lacks %s: %v", name, advertised)
		}
	}
	if advertised[tool.CronPauseSelfName] {
		t.Errorf("ordinary turn advertised CronPauseSelf")
	}

	tasks, err := service.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v, want one", tasks)
	}
	task := tasks[0]
	if task.TargetSessionID != session.ID || task.WorkspaceID != session.WorkspaceID ||
		task.Model != "anthropic/claude-test" || task.Title != "Daily digest" {
		t.Errorf("task = %+v, want the session binding, model, and title", task)
	}
	renamed, err := store.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Title != "Daily digest" {
		t.Errorf("session title = %q, want Daily digest", renamed.Title)
	}

	failure := toolFailure(t, store, session.ID, tool.CronPauseSelfName)
	if failure.Error.Type != "permission_denied" ||
		failure.Error.Message != "CronPauseSelf is only available while running a scheduled automation." {
		t.Errorf("CronPauseSelf in ordinary turn = %+v", failure.Error)
	}
	stillActive, err := service.Get(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stillActive.LifecycleStatus != state.AutomationActive {
		t.Errorf("task after ordinary-turn pause attempt = %+v", stillActive)
	}
}

// A subagent spawned during a scheduled run inherits the mutation-tool
// restriction: it cannot create, update, or delete automations and receives no
// run identity, so CronPauseSelf stays hidden and its prompt carries no
// scheduled-task transcript marker.
func TestAutomationTurnSubagentInheritsMutationRestriction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, session := newCompactionSession(t)
	service := automation.New(store, nil, automation.Options{})
	task, err := service.Create(ctx, automation.CreateInput{
		WorkspaceID: session.WorkspaceID, Title: "Parent task", Prompt: "Check",
		CronExpr: "0 9 * * *", Recurring: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	runID := protocol.AutomationRunID(task.ID, 1_730_000_000_000)
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{ID: "call_subagent", Name: "subagent",
			Input: `{"agent":"general","description":"check","prompt":"Do the check"}`}}},
		fake.Step{ToolCalls: []provider.ToolCall{{ID: "call_child_create", Name: tool.CronCreateName,
			Input: `{"cron":"0 9 * * *","prompt":"Recursive","title":"Recursive"}`}}},
		fake.Step{Deltas: []string{"child done"}},
		fake.Step{Deltas: []string{"parent done"}},
	)
	runtime := startCronRuntime(t, store, model, service, "anthropic/claude-test")
	if _, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "Run check", Delivery: protocol.InboxDeliveryQueue,
		Source: state.InboxSource{Type: state.InboxSourceAutomation, ID: runID},
	}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("parent execution = %+v, want succeeded", execution)
	}
	children, err := store.DescendantSessionIDs(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(children) != 1 {
		t.Fatalf("children = %v, want one subagent", children)
	}
	childID := children[0]
	requests := model.Requests()
	if len(requests) != 4 {
		t.Fatalf("provider requests = %d, want four steps", len(requests))
	}
	childTools := toolNames(requests[1].Tools)
	for _, name := range []string{tool.CronCreateName, tool.CronUpdateName, tool.CronDeleteName, tool.CronPauseSelfName} {
		if childTools[name] {
			t.Errorf("automation subagent advertised %s", name)
		}
	}
	if !childTools[tool.CronListName] {
		t.Errorf("automation subagent lacks CronList: %v", childTools)
	}
	failure := toolFailure(t, store, childID, tool.CronCreateName)
	if failure.Error.Type != "permission_denied" ||
		failure.Error.Message != "CronCreate is not allowed while running a scheduled automation." {
		t.Errorf("child CronCreate failure = %+v", failure.Error)
	}
	childMessages, err := store.ListMessages(ctx, childID)
	if err != nil {
		t.Fatal(err)
	}
	if len(childMessages) == 0 || childMessages[0].Source != "" {
		t.Errorf("child prompt messages = %+v, want no scheduled-task source marker", childMessages)
	}
	tasks, err := service.List(ctx)
	if err != nil || len(tasks) != 1 {
		t.Errorf("tasks after automation subagent = %+v, %v; want only the parent task", tasks, err)
	}
}
