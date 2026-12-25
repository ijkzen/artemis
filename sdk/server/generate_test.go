package server_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// TestClientGenerateRunsHooksAndLeavesSessionUntouched proves sdk.Client.Generate
// drives POST /generate and the server hook chain, returns text and normalized
// usage, and appends no durable event, message, inbox item, or execution.
func TestClientGenerateRunsHooksAndLeavesSessionUntouched(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	models := fake.New(fake.Step{Deltas: []string{"generated ", "answer"}, Usage: &provider.Usage{InputTokens: 11, OutputTokens: 4}})
	hooks := hook.NewRegistry()
	modelRequestKinds := 0
	hooks.OnSessionGenerate(func(ev *hook.SessionGenerate) {
		if len(ev.Messages) != 1 || ev.Messages[0].Role != hook.MessageRoleUser {
			t.Errorf("generate hook messages = %+v, want only the trailing prompt", ev.Messages)
		}
	}, hook.ModelHookOption{ProviderID: "prov"})
	hooks.OnSessionModelRequest(func(ev *hook.SessionModelRequest) {
		if ev.Kind == hook.RequestKindGenerate {
			modelRequestKinds++
		}
	}, hook.ModelHookOption{ProviderID: "prov"})

	_, client := runtimeServer(t, t.TempDir(), agent.Options{
		Provider: models,
		Hooks:    hooks,
		Model:    "prov/model-a",
	})
	_, session := workspaceAndSession(t, client)
	before, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync before: %v", err)
	}

	out, err := client.Generate(ctx, session.ID, "independent prompt")
	if err != nil {
		t.Fatalf("client.Generate: %v", err)
	}
	if out.Text != "generated answer" {
		t.Errorf("Generate text = %q, want generated answer", out.Text)
	}
	if usage, ok := out.Usage.Get(); !ok || usage.InputTokens != 11 || usage.OutputTokens != 4 {
		t.Errorf("Generate usage = %+v (set=%v)", usage, ok)
	}
	if models.Calls() != 1 || modelRequestKinds != 1 {
		t.Errorf("provider calls = %d, model.request generate hooks = %d, want 1/1", models.Calls(), modelRequestKinds)
	}
	after, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync after: %v", err)
	}
	if after.Watermark != before.Watermark || len(after.Messages) != len(before.Messages) || len(after.Inbox) != len(before.Inbox) {
		t.Errorf("Generate mutated durable session state: before watermark=%d messages=%d inbox=%d; after watermark=%d messages=%d inbox=%d",
			before.Watermark, len(before.Messages), len(before.Inbox), after.Watermark, len(after.Messages), len(after.Inbox))
	}
	if _, ok := after.Execution.Get(); ok {
		t.Errorf("Generate created an execution state: %+v", after.Execution.Or(protocol.ExecutionState{}))
	}
}

// TestClientGenerateShortCircuitAndErrors proves a hook result skips the
// provider through the SDK, and server error codes cross back as *sdk.APIError.
func TestClientGenerateShortCircuitAndErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	models := fake.New(fake.Step{Deltas: []string{"unused"}})
	hooks := hook.NewRegistry()
	shortText := "short-circuited by hook"
	hooks.OnSessionGenerate(func(ev *hook.SessionGenerate) { ev.Result = &shortText })

	_, client := runtimeServer(t, t.TempDir(), agent.Options{
		Provider: models, Hooks: hooks, Model: "prov/model-a",
	})
	_, session := workspaceAndSession(t, client)

	out, err := client.Generate(ctx, session.ID, "short circuit")
	if err != nil || out.Text != shortText || out.Usage.IsSet() {
		t.Fatalf("short-circuit Generate = %+v, %v", out, err)
	}
	if models.Calls() != 0 {
		t.Errorf("short-circuit Generate called provider %d times", models.Calls())
	}

	_, err = client.Generate(ctx, protocol.ID(protocol.NewID(protocol.PrefixSession)), "missing")
	var apiErr *sdk.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound || apiErr.Code != "session_not_found" {
		t.Errorf("missing session Generate error = %v, want 404 session_not_found APIError", err)
	}
}

// TestClientGenerateMapsProviderRateLimit proves a provider rate limit during
// Generate surfaces as a 429 *sdk.APIError carrying the provider code.
func TestClientGenerateMapsProviderRateLimit(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	models := fake.New(fake.Step{Err: &provider.Error{Code: provider.CodeRateLimited, Message: "slow down", StatusCode: 429}})
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models, Model: "prov/model-a"})
	_, session := workspaceAndSession(t, client)

	_, err := client.Generate(ctx, session.ID, "trigger rate limit")
	var apiErr *sdk.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests || apiErr.Code != provider.CodeRateLimited {
		t.Fatalf("rate-limited Generate error = %v, want 429 rate_limited *sdk.APIError", err)
	}
}
