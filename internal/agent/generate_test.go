package agent_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func strPtr(value string) *string { return &value }

// TestGenerateSessionResultShortCircuitsWithoutProviderOrSessionWrites proves
// a session.generate hook result returns text with no model call and no inbox,
// message, or execution writes.
func TestGenerateSessionResultShortCircuitsWithoutProviderOrSessionWrites(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	models := fake.New(fake.Step{Deltas: []string{"must not run"}})
	registry := hook.NewRegistry()
	modelRequestCalls := 0
	registry.OnSessionGenerate(func(ev *hook.SessionGenerate) {
		if len(ev.Messages) == 0 {
			t.Error("generate hook saw no messages")
		} else if last := ev.Messages[len(ev.Messages)-1]; last.Role != hook.MessageRoleUser {
			t.Errorf("trailing hook message role = %s, want user", last.Role)
		}
		ev.Result = strPtr("hook supplied text")
	})
	registry.OnSessionModelRequest(func(*hook.SessionModelRequest) { modelRequestCalls++ })

	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.Hooks = registry
		opts.Model = "prov/model-a"
	})
	result, err := runtime.GenerateSession(context.Background(), session.ID, "standalone prompt")
	if err != nil {
		t.Fatalf("GenerateSession: %v", err)
	}
	if result.Text != "hook supplied text" || result.Usage != nil {
		t.Errorf("result = %+v, want hook text and nil usage", result)
	}
	if models.Calls() != 0 || modelRequestCalls != 0 {
		t.Errorf("provider calls = %d, model.request calls = %d, want 0/0", models.Calls(), modelRequestCalls)
	}
	if messages, _ := store.ListMessages(context.Background(), session.ID); len(messages) != 0 {
		t.Errorf("durable messages written = %d, want 0", len(messages))
	}
	if inbox, _ := store.ListInbox(context.Background(), session.ID); len(inbox) != 0 {
		t.Errorf("inbox items written = %d, want 0", len(inbox))
	}
	if _, err := store.LatestExecution(context.Background(), session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("LatestExecution error = %v, want ErrNotFound", err)
	}
}

// TestGenerateSessionRunsHooksAndHistoryWithoutDurableWrites proves the
// request carries current context and history plus the prompt, runs
// session.generate and model.request (kind generate), ignores tool calls,
// normalizes usage/cost, and leaves durable history and inbox untouched.
func TestGenerateSessionRunsHooksAndHistoryWithoutDurableWrites(t *testing.T) {
	t.Parallel()

	store, workspace, session := openStore(t)
	seedCompactionTurn(t, store, session.ID, "earlier question", "earlier answer")
	messagesBefore, err := store.ListMessages(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListMessages before: %v", err)
	}

	models := fake.New(fake.Step{
		Deltas:    []string{"part one ", "part two"},
		ToolCalls: []provider.ToolCall{{ID: "tc_1", Name: "read", Input: `{"path":"x"}`}},
		Usage:     &provider.Usage{InputTokens: 42, OutputTokens: 7},
	})
	registry := hook.NewRegistry()
	sawModelRequestKind := hook.SessionRequestKind("")
	registry.OnSessionGenerate(func(ev *hook.SessionGenerate) {
		if ev.Agent != "custom-agent" || ev.SessionID != session.ID || ev.Model.ProviderID != "prov" {
			t.Errorf("generate scope agent=%q session=%q model=%+v", ev.Agent, ev.SessionID, ev.Model)
		}
		if ev.Options.MaxTokens != nil {
			t.Errorf("default generate MaxTokens = %v, want nil (provider default)", *ev.Options.MaxTokens)
		}
		if len(ev.Messages) != 3 {
			t.Errorf("hook messages = %d, want 2 history + 1 prompt", len(ev.Messages))
		}
		if _, ok := ev.Tools["read"]; !ok && len(ev.Tools) == 0 {
			t.Error("generate hook got empty tools map despite tool runtime")
		}
		ev.System = append(ev.System, hook.NewTextSystemPart("hooked generate rule"))
		ev.Options.MaxTokens = floatPtr(777)
	})
	registry.OnSessionModelRequest(func(ev *hook.SessionModelRequest) {
		sawModelRequestKind = ev.Kind
		ev.Headers["X-Gen-Hook"] = "1"
	}, hook.ModelHookOption{ProviderID: "prov"})

	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.Hooks = registry
		opts.Model = "prov/model-a"
		opts.SystemPrompt = func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{
				System: "session system prefix", Model: "prov/model-a", AgentID: "custom-agent",
			}, nil
		}
		opts.NormalizeUsage = func(_ context.Context, workspaceID, model string, raw *provider.Usage) *protocol.UsageData {
			if workspaceID != workspace.ID || model != "prov/model-a" || raw == nil {
				t.Errorf("NormalizeUsage args workspace=%q model=%q raw=%+v", workspaceID, model, raw)
			}
			return &protocol.UsageData{
				InputTokens: raw.InputTokens, OutputTokens: raw.OutputTokens, Source: "provider", CostUSD: strPtr("0.0123"),
			}
		}
	})

	result, err := runtime.GenerateSession(context.Background(), session.ID, "transient question")
	if err != nil {
		t.Fatalf("GenerateSession: %v", err)
	}
	if result.Text != "part one part two" {
		t.Errorf("text = %q, want part one part two", result.Text)
	}
	if result.Usage == nil || result.Usage.CostUSD == nil || *result.Usage.CostUSD != "0.0123" || result.Usage.InputTokens != 42 {
		t.Errorf("normalized usage = %+v", result.Usage)
	}
	if sawModelRequestKind != hook.RequestKindGenerate {
		t.Errorf("model.request kind = %q, want generate", sawModelRequestKind)
	}

	requests := models.Requests()
	if len(requests) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(requests))
	}
	got := requests[0]
	if got.System != "session system prefix\nhooked generate rule" {
		t.Errorf("request system = %q", got.System)
	}
	if got.MaxOutputTokens != 777 {
		t.Errorf("request MaxOutputTokens = %d, want 777", got.MaxOutputTokens)
	}
	// Effort comes from Model's variant via the provider registry, not an
	// independent per-request ReasoningEffort option on the TurnContext.
	if got.Options.Headers["X-Gen-Hook"] != "1" || got.Options.ReasoningEffort != "" {
		t.Errorf("request headers/effort = %v/%q, want variant-driven effort and hook header", got.Options.Headers, got.Options.ReasoningEffort)
	}
	if len(got.Messages) != 3 || got.Messages[0].Text != "earlier question" || got.Messages[2].Text != "transient question" {
		t.Errorf("request messages = %+v", got.Messages)
	}

	messagesAfter, err := store.ListMessages(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListMessages after: %v", err)
	}
	if len(messagesAfter) != len(messagesBefore) {
		t.Errorf("durable messages = %d, want unchanged %d", len(messagesAfter), len(messagesBefore))
	}
	if inbox, _ := store.ListInbox(context.Background(), session.ID); len(inbox) != 0 {
		t.Errorf("inbox after generate = %d items, want 0", len(inbox))
	}
	if _, err := store.LatestExecution(context.Background(), session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("generate opened an execution: %v", err)
	}
	if _, _, ok := runtime.Streaming(session.ID); ok {
		t.Error("generate left session streaming state set")
	}
}

// TestGenerateSessionPropagatesProviderFailure proves model errors surface to
// the caller with their provider code and do not write session state.
func TestGenerateSessionPropagatesProviderFailure(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	models := fake.New(fake.Step{Err: &provider.Error{
		Code: provider.CodeRateLimited, Message: "slow down", Retryable: true, StatusCode: 429,
	}})
	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.Model = "prov/model-a"
	})
	_, err := runtime.GenerateSession(context.Background(), session.ID, "will fail")
	var providerErr *provider.Error
	if !errors.As(err, &providerErr) || providerErr.Code != provider.CodeRateLimited || providerErr.StatusCode != 429 {
		t.Fatalf("GenerateSession error = %v, want rate_limited provider error", err)
	}
	if messages, _ := store.ListMessages(context.Background(), session.ID); len(messages) != 0 {
		t.Errorf("failed generate wrote %d messages", len(messages))
	}
}

func floatPtr(value float64) *float64 { return &value }
