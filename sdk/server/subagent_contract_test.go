package server_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/sdk"
)

func TestDaemonSubagentCatalogModelValidationAndProfileModel(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	configPath := filepath.Join(baseDir, "artemis.json")
	providerModels := map[string]any{
		"default": map[string]any{"name": "Default"},
		"alpha": map[string]any{
			"name": "Alpha",
			"variants": []any{
				map[string]any{"id": "fast", "settings": map[string]any{"reasoningEffort": "low"}},
			},
		},
	}
	providersJSON := map[string]any{
		"p": map[string]any{
			"protocol": "openai-chat",
			"baseURL":  "http://127.0.0.1:9/v1",
			"models":   providerModels,
		},
	}
	doc := map[string]any{
		"model":     "p/default",
		"providers": providersJSON,
		"agents": map[string]any{
			"researcher": map[string]any{
				"description": "Researcher", "model": "p/alpha#fast", "prompt": "RESEARCHER PROFILE PROMPT",
			},
			"badmodel": map[string]any{
				"description": "Bad model", "model": "p/alpha#missing", "prompt": "BAD MODEL PROMPT",
			},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	settings := config.DefaultSettings()
	settings.Model = "p/default"
	settings.Providers = map[string]config.Provider{
		"p": {
			ID: "p", Name: "P", Protocol: "openai-chat", BaseURL: "http://127.0.0.1:9/v1",
			Models: providerModels,
		},
	}

	startServer := func(t *testing.T, model provider.Provider) (*daemon.Server, *sdk.Client) {
		t.Helper()
		catalogService, err := catalog.New(catalog.Options{
			Dir:            t.TempDir(),
			DisableRefresh: true,
			Getenv:         func(string) string { return "" },
			Config: func(context.Context, string) (*config.Resolved, error) {
				return &config.Resolved{Settings: settings}, nil
			},
			Providers: func(context.Context, string) ([]catalog.Status, error) {
				return []catalog.Status{{
					ID: "p", Protocol: "openai-chat", BaseURL: "http://127.0.0.1:9/v1", Available: true,
				}}, nil
			},
		})
		if err != nil {
			t.Fatalf("catalog.New: %v", err)
		}
		d, err := daemon.Start(ctx, daemon.Options{
			StateDir:   t.TempDir(),
			ConfigHome: t.TempDir(),
			ConfigPath: configPath,
			Logger:     quietLogger(),
			Agent:      agent.Options{Provider: model},
			Catalog:    catalogService,
		})
		if err != nil {
			t.Fatalf("daemon.Start: %v", err)
		}
		transport := clientkit.NewHandlerTransport(d.Handler())
		client, err := sdk.NewClient(sdk.Config{Transport: transport, Token: sdk.StaticToken(d.LocalToken())})
		if err != nil {
			t.Fatalf("sdk.NewClient: %v", err)
		}
		if err := client.Connect(ctx); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		t.Cleanup(func() {
			_ = client.Close()
			_ = transport.Close()
			_ = d.Shutdown(context.Background())
		})
		return d, client
	}

	t.Run("agent profile model runs", func(t *testing.T) {
		model := fake.New(
			subagentCallStepWithFields(map[string]any{"agent": "researcher"}),
			fake.Step{Deltas: []string{"researcher answer"}},
			fake.Step{Deltas: []string{"parent answer"}},
		)
		_, client := startServer(t, model)
		_, session := workspaceAndSession(t, client)
		if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "go"}); err != nil {
			t.Fatal(err)
		}
		waitSessionIdle(t, client, session.ID)

		success := toolSuccessOf(t, readLog(t, ctx, client, session.ID, 0), "subagent")
		childID := subagentChildID(t, success)
		child, err := client.GetSession(ctx, childID)
		if err != nil {
			t.Fatal(err)
		}
		if agentID, ok := child.AgentID.Get(); !ok || agentID != "researcher" {
			t.Errorf("child agent = %q/%v, want researcher", agentID, ok)
		}
		if modelRef, ok := child.Model.Get(); !ok || modelRef != "p/alpha#fast" {
			t.Errorf("child model = %q/%v, want p/alpha#fast", modelRef, ok)
		}
		sawPromptAndModel := false
		for _, request := range model.Requests() {
			if request.Model == "p/alpha#fast" && strings.Contains(request.System, "RESEARCHER PROFILE PROMPT") {
				sawPromptAndModel = true
			}
		}
		if !sawPromptAndModel {
			t.Errorf("no child model request carried p/alpha#fast")
		}
	})

	t.Run("explicit model beats agent model", func(t *testing.T) {
		model := fake.New(
			subagentCallStepWithFields(map[string]any{"agent": "researcher", "model": "p/default"}),
			fake.Step{Deltas: []string{"researcher answer"}},
			fake.Step{Deltas: []string{"parent answer"}},
		)
		_, client := startServer(t, model)
		_, session := workspaceAndSession(t, client)
		if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "go"}); err != nil {
			t.Fatal(err)
		}
		waitSessionIdle(t, client, session.ID)
		childID := subagentChildID(t, toolSuccessOf(t, readLog(t, ctx, client, session.ID, 0), "subagent"))
		child, err := client.GetSession(ctx, childID)
		if err != nil {
			t.Fatal(err)
		}
		if modelRef, ok := child.Model.Get(); !ok || modelRef != "p/default" {
			t.Errorf("child model = %q/%v, want explicit p/default", modelRef, ok)
		}
	})

	badCases := []struct {
		name  string
		input map[string]any
		code  string
	}{
		{"explicit invalid variant", map[string]any{"agent": "general", "model": "p/alpha#missing"}, "model_variant_unavailable"},
		{"unknown provider model", map[string]any{"agent": "general", "model": "other/model"}, "model_unavailable"},
		{"agent invalid variant", map[string]any{"agent": "badmodel"}, "model_variant_unavailable"},
		{"unknown agent", map[string]any{"agent": "unknown-agent"}, "unknown_agent"},
		{"primary agent", map[string]any{"agent": "plan"}, "invalid_agent"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			input := map[string]any{"description": "task", "prompt": "do work"}
			for key, value := range tc.input {
				input[key] = value
			}
			model := fake.New(subagentCallStepWithFields(input), fake.Step{Deltas: []string{"handled failure"}})
			_, client := startServer(t, model)
			workspace, session := workspaceAndSession(t, client)
			if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "go"}); err != nil {
				t.Fatal(err)
			}
			waitSessionIdle(t, client, session.ID)

			failure := toolFailedOf(t, readLog(t, ctx, client, session.ID, 0), "subagent")
			if failure.Error.Type != tc.code {
				t.Errorf("failure = %+v, want %s", failure.Error, tc.code)
			}
			list, err := client.ListSessions(ctx, sdk.ListSessionsRequest{WorkspaceID: workspace.ID})
			if err != nil {
				t.Fatal(err)
			}
			if len(list.Items) != 1 || list.Items[0].ID != session.ID {
				t.Errorf("sessions = %+v, want only root session (no orphan child)", list.Items)
			}
		})
	}
}

func subagentCallStepWithFields(fields map[string]any) fake.Step {
	input := map[string]any{"description": "task", "prompt": "child prompt", "background": false}
	for key, value := range fields {
		input[key] = value
	}
	raw, err := json.Marshal(input)
	if err != nil {
		panic(err)
	}
	return fake.Step{
		Deltas: []string{"Delegating."},
		ToolCalls: []provider.ToolCall{{
			ID: "provider_call_subagent", Name: "subagent", Input: string(raw),
		}},
	}
}
