package agent_test

import (
	"context"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

// TestTurnPinsTheCatalogSelectionAndFitsTheOutputBudget proves the exact
// selection reaches the provider and the turn's delivery records it.
func TestTurnPinsTheCatalogSelectionAndFitsTheOutputBudget(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	model := fake.New(fake.Step{Deltas: []string{"done"}})
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.SystemPrompt = func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{
				System:        "PREFIX",
				Model:         "anthropic/claude-sonnet-5#high",
				ContextWindow: 10_000,
				OutputLimit:   8_000,
			}, nil
		}
	})
	promptSession(t, store, runtime, session, "hello")
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v", execution)
	}
	requests := model.Requests()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want one", len(requests))
	}
	if requests[0].Model != "anthropic/claude-sonnet-5#high" {
		t.Errorf("request model = %q, want the pinned selection", requests[0].Model)
	}
	if requests[0].MaxOutputTokens <= 0 || requests[0].MaxOutputTokens > 8_000 {
		t.Errorf("max output tokens = %d, want a fitted budget", requests[0].MaxOutputTokens)
	}

	events, err := store.ReadEvents(context.Background(), session.ID, 0, 1<<62, 100)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	var pinned string
	for _, event := range events {
		if event.Type != protocol.EventInboxDelivered {
			continue
		}
		decoded, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode inbox.delivered: %v", err)
		}
		pinned = decoded.(*protocol.InboxDeliveredData).Model
	}
	if pinned != "anthropic/claude-sonnet-5#high" {
		t.Errorf("pinned model on inbox.delivered = %q, want the exact selection", pinned)
	}
}

// TestMissingUsageIsMarkedUnavailable proves a provider that reports no usage
// produces a durable unavailable record rather than an estimate.
func TestMissingUsageIsMarkedUnavailable(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	model := fake.New(fake.Step{Deltas: []string{"done"}})
	var seen *provider.Usage
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.NormalizeUsage = func(_ context.Context, _ string, model string, usage *provider.Usage) *protocol.UsageData {
			seen = usage
			if usage == nil {
				return &protocol.UsageData{Source: "unavailable", ModelID: model}
			}
			return &protocol.UsageData{Source: "provider", InputTokens: usage.InputTokens}
		}
	})
	promptSession(t, store, runtime, session, "hello")
	waitTerminalExecution(t, store, session.ID)
	if seen != nil {
		t.Errorf("normalizer received usage %+v, want nil for an unreported stream", seen)
	}
	messages, err := store.ListMessages(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var assistant *protocol.UsageData
	for i := range messages {
		if messages[i].Role == "assistant" {
			assistant = messages[i].Usage
		}
	}
	if assistant == nil || assistant.Source != "unavailable" {
		t.Fatalf("assistant usage = %+v, want source unavailable", assistant)
	}
	if assistant.InputTokens != 0 || assistant.OutputTokens != 0 || assistant.TotalTokens != 0 {
		t.Errorf("missing usage counts = %+v, want zero, never estimated", assistant)
	}
}

// TestReportedUsageReachesTheNormalizer proves raw provider counts are passed
// to the catalog normalizer, not re-created in the agent.
func TestReportedUsageReachesTheNormalizer(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	model := fake.New(fake.Step{Deltas: []string{"done"}, Usage: &provider.Usage{
		InputTokens: 7, OutputTokens: 3, TotalTokens: 10,
	}})
	var seen *provider.Usage
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.NormalizeUsage = func(_ context.Context, _, _ string, usage *provider.Usage) *protocol.UsageData {
			seen = usage
			return &protocol.UsageData{Source: "provider", InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens}
		}
	})
	promptSession(t, store, runtime, session, "hello")
	waitTerminalExecution(t, store, session.ID)
	if seen == nil || seen.InputTokens != 7 || seen.OutputTokens != 3 || seen.TotalTokens != 10 {
		t.Errorf("normalizer usage = %+v, want the provider report", seen)
	}
}
