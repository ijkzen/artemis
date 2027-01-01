package daemon_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

// resolvedSixModelConfig is two providers with three models each (six total),
// no top-level default model: p1/aaa-notool is lexically first in p1 but has
// tools disabled, so catalog fallback must skip it and pick p1/alpha.
const resolvedSixModelConfig = `{
  "providers": {
    "p1": {
      "name": "P1", "protocol": "openai-chat", "baseURL": "http://127.0.0.1:9/v1", "auth": {"type": "none"},
      "models": {
        "aaa-notool": {"name": "NoTool", "tools": false},
        "alpha": {"name": "Alpha", "tools": true, "variants": [{"id": "high", "settings": {"reasoningEffort": "high"}}, {"id": "low", "settings": {"reasoningEffort": "low"}}]},
        "beta": {"name": "Beta", "tools": true}
      }
    },
    "p2": {
      "name": "P2", "protocol": "openai-chat", "baseURL": "http://127.0.0.1:9/v1", "auth": {"type": "none"},
      "models": {
        "gamma": {"name": "Gamma", "tools": true, "variants": [{"id": "high", "settings": {"reasoningEffort": "high"}}]},
        "delta": {"name": "Delta", "tools": true},
        "epsilon": {"name": "Epsilon", "tools": true}
      }
    }
  }
}`

// TestResolvedModelEndpointEqualsTurnRuntime covers the exact six-model,
// all-default scenario: chip resolution endpoint and real turn requests return
// the identical model + thought-level pair across default, agent-default, and
// manual-session-pair stages.
func TestResolvedModelEndpointEqualsTurnRuntime(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	configHome := filepath.Join(base, "config")
	home := filepath.Join(base, "home")
	for _, dir := range []string{configHome, home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(configHome, "artemis.jsonc"), []byte(resolvedSixModelConfig), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	models := fake.New()
	models.Route = func(req provider.Request) int { return -1 }
	srv := startTestServer(t, daemon.Options{
		StateDir:   filepath.Join(base, "state"),
		ConfigHome: configHome,
		Home:       home,
		Agent:      agent.Options{Provider: models},
	})
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(httpServer.Close)
	httpClient := &http.Client{Transport: &bearerTransport{token: srv.LocalToken(), base: http.DefaultTransport}}
	api, err := protocol.NewClient(httpServer.URL, protocol.WithClient(httpClient))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ctx := context.Background()
	ws, err := api.CreateWorkspace(ctx, &protocol.CreateWorkspaceRequest{Root: protocol.NewOptString(t.TempDir())})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	// Sanity on fixture shape: the raw /models listing puts p1/aaa-notool first.
	list, err := api.ListModels(ctx, protocol.ListModelsParams{WorkspaceID: protocol.NewOptID(ws.ID)})
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if len(list.Models) != 6 || list.Models[0].ID != "p1/aaa-notool" {
		ids := make([]string, 0, len(list.Models))
		for _, m := range list.Models {
			ids = append(ids, m.ID)
		}
		t.Fatalf("catalog listing = %v, want 6 models with p1/aaa-notool first", ids)
	}

	newSess := func() protocol.ID {
		s, err := api.CreateSession(ctx, &protocol.CreateSessionRequest{WorkspaceID: ws.ID})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		return s.ID
	}
	resolveSession := func(id protocol.ID) string {
		r, err := api.GetResolvedModel(ctx, protocol.GetResolvedModelParams{ID: ws.ID, SessionID: protocol.NewOptString(string(id))})
		if err != nil {
			t.Fatalf("GetResolvedModel session: %v", err)
		}
		return r.Model
	}
	resolveDraft := func() string {
		r, err := api.GetResolvedModel(ctx, protocol.GetResolvedModelParams{ID: ws.ID, Agent: protocol.NewOptString("build")})
		if err != nil {
			t.Fatalf("GetResolvedModel draft: %v", err)
		}
		return r.Model
	}
	runAndFirstModel := func(id protocol.ID, promptText string) string {
		// Find primary request carrying promptText as first user message.
		if _, err := api.CreatePrompt(ctx, &protocol.PromptRequest{
			Text:     protocol.NewOptString(promptText),
			Delivery: protocol.OptInboxDelivery{Value: protocol.InboxDeliveryQueue, Set: true},
		}, protocol.CreatePromptParams{ID: id}); err != nil {
			t.Fatalf("CreatePrompt: %v", err)
		}
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			syncView, sErr := api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: id})
			if sErr == nil && syncView.Execution.Set && syncView.Execution.Value.Status == protocol.ExecutionStatusSucceeded {
				for _, req := range models.Requests() {
					if len(req.Tools) > 0 && lastMessageText(req) == promptText {
						return req.Model
					}
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("turn never completed for prompt %q", promptText)
		return ""
	}

	// Stage 1: everything default -> catalog fallback model p1/alpha at its
	// highest reasoning variant (#high, even though array lists low after it).
	s1 := newSess()
	if got := resolveSession(s1); got != "p1/alpha#high" {
		t.Fatalf("all-default resolved model = %q, want p1/alpha#high (fallback max level)", got)
	}
	if got := resolveDraft(); got != "p1/alpha#high" {
		t.Errorf("all-default draft resolved model = %q, want p1/alpha#high", got)
	}
	if got := runAndFirstModel(s1, "turn-default"); got != "p1/alpha#high" {
		t.Errorf("stage 1 turn model = %q, want endpoint's p1/alpha#high", got)
	}

	// Stage 2: set agent default pair p2/gamma + high on an untouched session.
	s2 := newSess()
	if _, err := api.PatchAgentDefinition(ctx, &protocol.AgentDefinitionPatch{
		Model: protocol.NewOptString("p2/gamma"), ThoughtLevel: protocol.NewOptString("high"),
	}, protocol.PatchAgentDefinitionParams{ID: ws.ID, Agent: "build"}); err != nil {
		t.Fatalf("PATCH build agent default failed: %v", err)
	}
	if got := resolveSession(s2); got != "p2/gamma#high" {
		t.Fatalf("agent-default resolved model = %q, want p2/gamma#high", got)
	}
	if got := runAndFirstModel(s2, "turn-agent-default"); got != "p2/gamma#high" {
		t.Errorf("stage 2 turn model = %q, want p2/gamma#high", got)
	}

	// Stage 3: manual pair on s2 wins over agent default (including bare level).
	patchReq := &protocol.UpdateSessionRequest{Model: protocol.NewOptString("p2/delta")}
	if _, err := api.UpdateSession(ctx, patchReq, protocol.UpdateSessionParams{ID: s2}); err != nil {
		t.Fatalf("UpdateSession manual: %v", err)
	}
	if got := resolveSession(s2); got != "p2/delta" {
		t.Fatalf("manual-session resolved model = %q, want p2/delta", got)
	}
	if got := runAndFirstModel(s2, "turn-manual-pair"); got != "p2/delta" {
		t.Errorf("stage 3 turn model = %q, want p2/delta", got)
	}

	// Stage 4: manual bare model pick of p1/alpha stays at its default variant
	// (bare reference), NOT promoted to the fallback max level.
	s3 := newSess()
	if _, err := api.UpdateSession(ctx, &protocol.UpdateSessionRequest{
		Model: protocol.NewOptString("p1/alpha"),
	}, protocol.UpdateSessionParams{ID: s3}); err != nil {
		t.Fatalf("UpdateSession manual bare: %v", err)
	}
	if got := resolveSession(s3); got != "p1/alpha" {
		t.Errorf("manual bare session resolved model = %q, want bare p1/alpha (not #high)", got)
	}
	if got := runAndFirstModel(s3, "turn-manual-bare"); got != "p1/alpha" {
		t.Errorf("manual bare turn model = %q, want bare p1/alpha", got)
	}
}
