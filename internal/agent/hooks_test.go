package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

func hookFloat(value float64) *float64 { return &value }

// TestSessionContextHookRewritesModelRequest proves a session.context hook
// sees the OpenCode-shaped request and its system, message, tool, and option
// edits reach the provider request.
func TestSessionContextHookRewritesModelRequest(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	models := fake.New(fake.Step{Deltas: []string{"answer"}})
	registry := hook.NewRegistry()
	var seen hook.SessionContext
	var seenSystem []hook.SystemPart
	var seenToolNames []string
	registry.OnSessionContext(func(event *hook.SessionContext) {
		seen = *event
		seenSystem = append([]hook.SystemPart(nil), event.System...)
		seenToolNames = make([]string, 0, len(event.Tools))
		for name := range event.Tools {
			seenToolNames = append(seenToolNames, name)
		}
		event.System = append(event.System, hook.NewTextSystemPart("Company policy"))
		event.Messages = append(event.Messages, hook.Message{
			Role:    hook.MessageRoleUser,
			Content: []hook.ContentPart{&hook.TextPart{Type: "text", Text: "hooked instruction"}},
		})
		if definition, ok := event.Tools["read"]; ok {
			definition.Description = "Hook read description"
			definition.Input = map[string]any{"type": "object"}
		}
		delete(event.Tools, "write")
		event.Tools["invented"] = &hook.SessionToolDefinition{Description: "not executable", Input: map[string]any{}}
		event.Options.MaxTokens = hookFloat(1234)
		event.Options.Temperature = hookFloat(0.25)
		if event.Options.Extra == nil {
			event.Options.Extra = map[string]any{}
		}
		event.Options.Extra["reasoningEffort"] = "high"
	})
	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.Hooks = registry
		opts.Model = "anthropic/claude-test"
		opts.SystemPrompt = func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{System: "base system", Model: "anthropic/claude-test", AgentID: "plan"}, nil
		}
	})
	promptSession(t, store, runtime, session, "hello")
	if execution := waitTerminalExecution(t, store, session.ID); execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", *execution)
	}

	requests := models.Requests()
	if len(requests) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(requests))
	}
	request := requests[0]
	if request.System != "base system\nCompany policy" {
		t.Errorf("system = %q, want base system plus hook part", request.System)
	}
	if len(request.Messages) != 2 || request.Messages[0].Text != "hello" || request.Messages[1].Text != "hooked instruction" {
		t.Errorf("messages = %+v, want the original prompt and appended hook message", request.Messages)
	}
	var readDescription string
	for _, definition := range request.Tools {
		switch definition.Name {
		case "write", "invented":
			t.Errorf("tool %q survived, want it dropped", definition.Name)
		case "read":
			readDescription = definition.Description
		}
	}
	if readDescription != "Hook read description" {
		t.Errorf("read description = %q, want the hook description", readDescription)
	}
	if request.MaxOutputTokens != 1234 {
		t.Errorf("max output tokens = %d, want the hook's 1234", request.MaxOutputTokens)
	}
	if request.Options.Temperature == nil || *request.Options.Temperature != 0.25 || request.Options.ReasoningEffort != "high" {
		t.Errorf("request options = %+v, want temperature 0.25 and reasoningEffort high", request.Options)
	}

	if seen.SessionID != session.ID || seen.Agent != "plan" {
		t.Errorf("hook identity = %s/%s, want %s/plan", seen.SessionID, seen.Agent, session.ID)
	}
	if seen.Model.ProviderID != "anthropic" || seen.Model.ID != "claude-test" {
		t.Errorf("hook model = %+v, want anthropic/claude-test", seen.Model)
	}
	if len(seenSystem) != 1 || seenSystem[0].Text != "base system" {
		t.Errorf("hook system parts = %+v, want the base system text part", seenSystem)
	}
	if seen.Messages == nil || len(seen.Messages) != 1 {
		t.Fatalf("hook messages = %+v, want the admitted prompt", seen.Messages)
	}
	if text, ok := seen.Messages[0].Content[0].(*hook.TextPart); !ok || text.Text != "hello" {
		t.Errorf("hook message content = %#v, want a text part saying hello", seen.Messages[0].Content)
	}
	hasRead, hasWrite := false, false
	for _, name := range seenToolNames {
		if name == "read" {
			hasRead = true
		}
		if name == "write" {
			hasWrite = true
		}
	}
	if !hasRead || !hasWrite {
		t.Errorf("hook tools = %v, want the advertised read and write tools", seenToolNames)
	}
	if seen.Options.MaxTokens == nil || *seen.Options.MaxTokens <= 0 {
		t.Errorf("hook options maxTokens = %v, want the fitted default before mutation", seen.Options.MaxTokens)
	}
}

// TestSessionContextHookPreservesToolExchangeShape proves a registered but
// non-mutating context hook round-trips provider messages without losing the
// assistant tool call or its tool result.
func TestSessionContextHookPreservesToolExchangeShape(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	if err := os.WriteFile(filepath.Join(session.Directory, "notes.txt"), []byte("tool file content\n"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	models := fake.New(
		fake.Step{Deltas: []string{"calling"}, ToolCalls: []provider.ToolCall{{
			ID: "call_provider", Name: "read", Input: `{"path":"notes.txt"}`,
		}}},
		fake.Step{Deltas: []string{"done"}},
	)
	registry := hook.NewRegistry()
	var secondRequestMessages []hook.Message
	calls := 0
	registry.OnSessionContext(func(event *hook.SessionContext) {
		calls++
		if calls == 2 {
			secondRequestMessages = event.Messages
		}
	})
	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.Hooks = registry
		opts.Model = "anthropic/claude-test"
	})
	promptSession(t, store, runtime, session, "please read")
	if execution := waitTerminalExecution(t, store, session.ID); execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", *execution)
	}

	requests := models.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	second := requests[1].Messages
	if len(second) != 3 {
		t.Fatalf("second request messages = %+v, want prompt, assistant call, tool result", second)
	}
	if second[1].Role != provider.RoleAssistant || len(second[1].ToolCalls) != 1 ||
		second[1].ToolCalls[0].ID != "call_provider" || second[1].ToolCalls[0].Name != "read" ||
		!strings.Contains(second[1].ToolCalls[0].Input, "notes.txt") {
		t.Errorf("assistant tool call = %+v, want the provider call preserved", second[1])
	}
	if second[2].Role != provider.RoleTool || second[2].ToolCallID != "call_provider" ||
		!strings.Contains(second[2].Text, "tool file content") {
		t.Errorf("tool result = %+v, want the read output for call_provider", second[2])
	}
	if len(secondRequestMessages) != 3 {
		t.Fatalf("hook messages = %d, want 3", len(secondRequestMessages))
	}
	var toolCall *hook.ToolCallPart
	for _, part := range secondRequestMessages[1].Content {
		if call, ok := part.(*hook.ToolCallPart); ok {
			toolCall = call
		}
	}
	if toolCall == nil || toolCall.ID != "call_provider" || toolCall.Name != "read" {
		t.Errorf("hook assistant content = %#v, want a tool-call part for call_provider", secondRequestMessages[1].Content)
	}
}

// TestCompactionHookSuppliesResultWithoutProviderCall proves a compaction
// hook may provide the summary itself, skipping the model request while the
// durable compaction record still forms.
func TestCompactionHookSuppliesResultWithoutProviderCall(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	seedCompactionTurn(t, store, session.ID, "first question", "first answer")
	seedCompactionTurn(t, store, session.ID, "second question", "second answer")
	models := fake.New(fake.Step{Deltas: []string{"should not be requested"}})
	summary := summaryWithHeadings("from the hook")
	registry := hook.NewRegistry()
	var seen hook.SessionCompaction
	registry.OnSessionCompaction(func(event *hook.SessionCompaction) {
		seen = *event
		seen.Messages = append([]hook.Message(nil), event.Messages...)
		event.Result = &hook.SessionCompactionResult{Summary: summary}
	})
	runtime := startCompactionRuntime(t, store, models, func(opts *agent.Options) {
		opts.Hooks = registry
		opts.Model = "anthropic/claude"
		opts.CompactionKeepTokens = 5
	})
	record, err := runtime.CompactSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	if record.Summary != strings.TrimSpace(summary) {
		t.Errorf("summary = %q, want the hook's summary", record.Summary)
	}
	if models.Calls() != 0 {
		t.Errorf("provider calls = %d, want 0 when the hook supplies the result", models.Calls())
	}
	if seen.SessionID != session.ID || seen.Agent != session.AgentID {
		t.Errorf("hook identity = %s/%s, want %s/%s", seen.SessionID, seen.Agent, session.ID, session.AgentID)
	}
	if seen.Model.ProviderID != "anthropic" || seen.Model.ID != "claude" {
		t.Errorf("hook model = %+v, want anthropic/claude", seen.Model)
	}
	if len(seen.Tools) != 0 {
		t.Errorf("hook tools = %+v, want a no-tool compaction request", seen.Tools)
	}
	if len(seen.Messages) != 2 {
		t.Fatalf("hook messages = %d, want the two older history messages before the prompt", len(seen.Messages))
	}
	for _, msg := range seen.Messages {
		if text, ok := msg.Content[0].(*hook.TextPart); ok && strings.Contains(text.Text, "Summarize only what") {
			t.Error("session.compaction hook saw the summary prompt, which V2 appends after hooks")
		}
	}
}

// TestCompactionHookRewritesSummaryRequest proves edits to system and
// messages on a compaction hook reach the provider's summary request.
func TestCompactionHookRewritesSummaryRequest(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	seedCompactionTurn(t, store, session.ID, "first question", "first answer")
	seedCompactionTurn(t, store, session.ID, "second question", "second answer")
	summary := summaryWithHeadings("rewritten request")
	models := fake.New(fake.Step{Deltas: []string{summary}})
	registry := hook.NewRegistry()
	registry.OnSessionCompaction(func(event *hook.SessionCompaction) {
		event.System = []hook.SystemPart{hook.NewTextSystemPart("hook compaction system")}
		event.Messages = []hook.Message{{
			Role:    hook.MessageRoleUser,
			Content: []hook.ContentPart{&hook.TextPart{Type: "text", Text: "hook compaction prompt"}},
		}}
	})
	var modelRequest hook.SessionModelRequest
	registry.OnSessionModelRequest(func(event *hook.SessionModelRequest) {
		modelRequest = *event
		event.Headers["x-compaction"] = "yes"
	})
	runtime := startCompactionRuntime(t, store, models, func(opts *agent.Options) {
		opts.Hooks = registry
		opts.Model = "anthropic/claude"
		opts.CompactionKeepTokens = 5
	})
	if _, err := runtime.CompactSession(ctx, session.ID); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	requests := models.Requests()
	if len(requests) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(requests))
	}
	if requests[0].System != "hook compaction system" {
		t.Errorf("summary request system = %q, want the hook system", requests[0].System)
	}
	if len(requests[0].Messages) != 2 || requests[0].Messages[0].Text != "hook compaction prompt" ||
		!strings.Contains(requests[0].Messages[1].Text, "## Objective") {
		t.Errorf("summary request messages = %+v, want the hook message plus appended prompt", requests[0].Messages)
	}
	if requests[0].Options.Headers["x-compaction"] != "yes" {
		t.Errorf("summary request headers = %v, want the model.request header", requests[0].Options.Headers)
	}
	if modelRequest.Kind != hook.RequestKindCompaction || modelRequest.SessionID != session.ID ||
		modelRequest.Model.ProviderID != "anthropic" || modelRequest.Model.ID != "claude" {
		t.Errorf("model.request event = %+v, want compaction for %s anthropic/claude", modelRequest, session.ID)
	}
}

// TestTitleHookSuppliesTitleWithoutProviderCall proves a title hook can set
// the session title and skip the naming request.
func TestTitleHookSuppliesTitleWithoutProviderCall(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	models := fake.New(fake.Step{Deltas: []string{"main answer"}})
	registry := hook.NewRegistry()
	var seen hook.SessionTitle
	registry.OnSessionTitle(func(event *hook.SessionTitle) {
		seen = *event
		seen.Messages = append([]hook.Message(nil), event.Messages...)
		title := "Hooked Title"
		event.Result = &title
	}, hook.ModelHookOption{ProviderID: "anthropic"})
	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.Hooks = registry
		opts.Model = "anthropic/claude-test"
		opts.TitleContext = func(context.Context, string, string) (*agent.TurnContext, error) {
			return &agent.TurnContext{Model: "anthropic/title-model", AgentID: "title"}, nil
		}
	})
	promptSession(t, store, runtime, session, "hello")
	if execution := waitTerminalExecution(t, store, session.ID); execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", *execution)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		stored, err := store.GetSession(ctx, session.ID)
		if err != nil {
			t.Fatalf("GetSession: %v", err)
		}
		if stored.Title == "Hooked Title" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("title = %q, want Hooked Title", stored.Title)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if models.Calls() != 1 {
		t.Errorf("provider calls = %d, want only the main request (no title call)", models.Calls())
	}
	if seen.SessionID != session.ID || seen.Model.ProviderID != "anthropic" || seen.Model.ID != "title-model" {
		t.Errorf("title hook event = %+v, want session %s and anthropic/title-model", seen, session.ID)
	}
	if len(seen.Messages) == 0 {
		t.Error("title hook saw no conversation messages")
	}
}

// TestSessionRetryHookCanVetoRetry proves the retry hook sees the proposed
// retry decision and can stop a retryable failure from retrying.
func TestSessionRetryHookCanVetoRetry(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	models := fake.New(
		fake.Step{Err: &provider.Error{Code: provider.CodeRateLimited, Message: "slow down", Retryable: true, StatusCode: 429}},
		fake.Step{Deltas: []string{"should not run"}},
	)
	registry := hook.NewRegistry()
	var seen hook.SessionRetry
	registry.OnSessionRetry(func(event *hook.SessionRetry) {
		seen = *event
		event.Decision = hook.SessionRetryDecision{Retry: false}
	})
	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.Hooks = registry
		opts.Model = "anthropic/claude-test"
	})
	promptSession(t, store, runtime, session, "hello")
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusFailed {
		t.Fatalf("execution = %+v, want failed after the hook vetoed the retry", *execution)
	}
	if models.Calls() != 1 {
		t.Errorf("provider calls = %d, want 1 (no retry)", models.Calls())
	}
	if seen.SessionID != session.ID || seen.Agent != protocol.DefaultAgentID || seen.Attempt != 2 {
		t.Errorf("retry event identity = session %s agent %s attempt %d, want %s/%s/2",
			seen.SessionID, seen.Agent, seen.Attempt, session.ID, protocol.DefaultAgentID)
	}
	if seen.Model.ProviderID != "anthropic" || seen.Model.ID != "claude-test" {
		t.Errorf("retry event model = %+v, want anthropic/claude-test", seen.Model)
	}
	if seen.Error.Type != provider.CodeRateLimited || seen.Error.Message != "slow down" ||
		seen.Error.Status == nil || *seen.Error.Status != 429 {
		t.Errorf("retry event error = %+v, want rate_limited/429 with the message", seen.Error)
	}
	if !seen.Decision.Retry || seen.Decision.Delay == nil {
		t.Errorf("proposed decision = %+v, want retry true with a delay", seen.Decision)
	}
}

// TestSessionRetryHookCanMakeTerminalFailureRetryable proves the retry hook
// can turn a terminal provider failure into one retry, honoring a zero delay.
func TestSessionRetryHookCanMakeTerminalFailureRetryable(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	models := fake.New(
		fake.Step{Err: &provider.Error{Code: provider.CodeAuth, Message: "denied", Retryable: false, StatusCode: 401}},
		fake.Step{Deltas: []string{"recovered"}},
	)
	registry := hook.NewRegistry()
	var seen hook.SessionRetry
	registry.OnSessionRetry(func(event *hook.SessionRetry) {
		seen = *event
		event.Decision = hook.SessionRetryDecision{Retry: true, Delay: hookFloat(0)}
	})
	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.Hooks = registry
		opts.Model = "anthropic/claude-test"
	})
	promptSession(t, store, runtime, session, "hello")
	if execution := waitTerminalExecution(t, store, session.ID); execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded after the hook allowed one retry", *execution)
	}
	if models.Calls() != 2 {
		t.Errorf("provider calls = %d, want 2", models.Calls())
	}
	if seen.Decision.Retry || seen.Decision.Delay != nil {
		t.Errorf("proposed decision = %+v, want retry false with no delay before the hook", seen.Decision)
	}
	if seen.Attempt != 2 {
		t.Errorf("attempt = %d, want 2", seen.Attempt)
	}
	if seen.Error.Type != provider.CodeAuth || seen.Error.Status == nil || *seen.Error.Status != 401 {
		t.Errorf("error = %+v, want provider_auth/401", seen.Error)
	}
}

// TestSessionModelRequestHookWiresHeadersAndBaseURL proves a model.request
// hook can overlay headers and override the endpoint for the dispatched
// provider request.
func TestSessionModelRequestHookWiresHeadersAndBaseURL(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	models := fake.New(fake.Step{Deltas: []string{"answer"}})
	registry := hook.NewRegistry()
	var seen hook.SessionModelRequest
	registry.OnSessionModelRequest(func(event *hook.SessionModelRequest) {
		seen = *event
		seen.Headers = make(map[string]string, len(event.Headers))
		for name, value := range event.Headers {
			seen.Headers[name] = value
		}
		event.Headers["x-hook"] = "yes"
		baseURL := "https://override.example.test/v1"
		event.BaseURL = &baseURL
	})
	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.Hooks = registry
		opts.Model = "anthropic/claude-test"
	})
	promptSession(t, store, runtime, session, "hello")
	if execution := waitTerminalExecution(t, store, session.ID); execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", *execution)
	}
	requests := models.Requests()
	if len(requests) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(requests))
	}
	request := requests[0]
	if request.Options.Headers["x-hook"] != "yes" {
		t.Errorf("request headers = %v, want x-hook=yes", request.Options.Headers)
	}
	if request.BaseURL != "https://override.example.test/v1" {
		t.Errorf("request baseURL = %q, want the hook override", request.BaseURL)
	}
	if seen.SessionID != session.ID || seen.Agent != protocol.DefaultAgentID ||
		seen.Kind != hook.RequestKindPrimary || seen.Model.ProviderID != "anthropic" ||
		seen.Model.ID != "claude-test" {
		t.Errorf("model.request event = %+v, want primary for %s", seen, session.ID)
	}
	if seen.BaseURL != nil || len(seen.Headers) != 0 {
		t.Errorf("initial event headers/baseURL = %v/%v, want empty defaults before the hook", seen.Headers, seen.BaseURL)
	}
}

// TestTitleHookRewritesTitleRequestAndModelRequestKind proves the title hook
// mutates the title request and the model.request hook fires for it with the
// title kind and agent.
func TestTitleHookRewritesTitleRequestAndModelRequestKind(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	models := fake.New(
		fake.Step{Deltas: []string{"main answer"}},
		fake.Step{Deltas: []string{"Generated Title"}},
	)
	registry := hook.NewRegistry()
	var titleEvent hook.SessionTitle
	var titleSystem []hook.SystemPart
	registry.OnSessionTitle(func(event *hook.SessionTitle) {
		titleEvent = *event
		titleSystem = append([]hook.SystemPart(nil), event.System...)
		event.System = append(event.System, hook.NewTextSystemPart("title hook system"))
	})
	var kinds []hook.SessionRequestKind
	var titleModelRequest hook.SessionModelRequest
	registry.OnSessionModelRequest(func(event *hook.SessionModelRequest) {
		kinds = append(kinds, event.Kind)
		if event.Kind == hook.RequestKindTitle {
			titleModelRequest = *event
			event.Headers["x-title-hook"] = "yes"
		}
	})
	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.Hooks = registry
		opts.Model = "anthropic/claude-test"
		opts.TitleContext = func(context.Context, string, string) (*agent.TurnContext, error) {
			return &agent.TurnContext{System: "title base", Model: "anthropic/title-model", AgentID: "title"}, nil
		}
	})
	promptSession(t, store, runtime, session, "hello")
	if execution := waitTerminalExecution(t, store, session.ID); execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", *execution)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		stored, err := store.GetSession(ctx, session.ID)
		if err != nil {
			t.Fatalf("GetSession: %v", err)
		}
		if stored.Title == "Generated Title" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("title = %q, want Generated Title", stored.Title)
		}
		time.Sleep(5 * time.Millisecond)
	}
	requests := models.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want main and title", len(requests))
	}
	titleRequest := requests[1]
	if titleRequest.System != "title base\ntitle hook system" {
		t.Errorf("title request system = %q, want the hook part appended", titleRequest.System)
	}
	if titleRequest.Options.Headers["x-title-hook"] != "yes" {
		t.Errorf("title request headers = %v, want x-title-hook=yes", titleRequest.Options.Headers)
	}
	if titleEvent.SessionID != session.ID || titleEvent.Model.ProviderID != "anthropic" ||
		titleEvent.Model.ID != "title-model" {
		t.Errorf("title hook event = %+v, want session %s anthropic/title-model", titleEvent, session.ID)
	}
	if len(titleSystem) != 1 || titleSystem[0].Text != "title base" {
		t.Errorf("title hook system = %+v, want the base title system", titleSystem)
	}
	if titleModelRequest.Kind != hook.RequestKindTitle || titleModelRequest.Agent != "title" {
		t.Errorf("title model.request event = %+v, want kind title agent title", titleModelRequest)
	}
	foundPrimary := false
	for _, kind := range kinds {
		if kind == hook.RequestKindPrimary {
			foundPrimary = true
		}
	}
	if !foundPrimary {
		t.Errorf("model.request kinds = %v, want a primary request too", kinds)
	}
}

// TestSessionRetryHookHugeDelayFallsBack proves an unrepresentable hook delay
// falls back to the computed retry delay instead of overflowing.
func TestSessionRetryHookHugeDelayFallsBack(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	models := fake.New(
		fake.Step{Err: &provider.Error{Code: provider.CodeRateLimited, Message: "slow down", Retryable: true}},
		fake.Step{Deltas: []string{"recovered"}},
	)
	registry := hook.NewRegistry()
	registry.OnSessionRetry(func(event *hook.SessionRetry) {
		event.Decision = hook.SessionRetryDecision{Retry: true, Delay: hookFloat(1e300)}
	})
	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.Hooks = registry
		opts.Model = "anthropic/claude-test"
	})
	promptSession(t, store, runtime, session, "hello")
	if execution := waitTerminalExecution(t, store, session.ID); execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded with the computed fallback delay", *execution)
	}
	if models.Calls() != 2 {
		t.Errorf("provider calls = %d, want 2", models.Calls())
	}
}
