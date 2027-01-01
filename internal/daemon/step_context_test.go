package daemon_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

// TestDaemonStepBoundaryResolvesNewConfigAndSessionSelection proves against a
// real daemon (config manager, context snapshot resolver, and instruction
// loader) that configuration revision reloads, instruction file edits, session
// agent changes, model/variant changes, and tool profile changes between Steps
// reach the next Step's provider request while one turn keeps one delivery.
func TestDaemonStepBoundaryResolvesNewConfigAndSessionSelection(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stateDir := t.TempDir()
	configHome := t.TempDir()
	home := t.TempDir()
	wsRoot := t.TempDir()

	writeConfigFile := func(name, body string) {
		t.Helper()
		path := filepath.Join(configHome, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	if err := os.WriteFile(filepath.Join(wsRoot, "AGENTS.md"), []byte("ROOT RULES REV ONE\n"), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	writeConfigFile("artemis.jsonc", `{"model":"fakeprov/model-a#low"}`)
	writeConfigFile(filepath.Join("agents", "beta.md"), `---
name: beta
description: Beta step profile
model: "fakeprov/agent-b#high"
thoughtLevel: high
tools:
  - read
permission:
  shell: deny
---
BETA AGENT PROMPT MARKER
`)

	probe := provider.ToolCall{ID: "c_probe", Name: "step_boundary_probe", Input: `{}`}
	var step1Hold, step2Hold func(context.Context)
	models := fake.New(
		fake.Step{
			ToolCalls: []provider.ToolCall{probe},
			Hold:      func(hctx context.Context) { step1Hold(hctx) },
		},
		fake.Step{
			ToolCalls: []provider.ToolCall{{ID: "c_probe_2", Name: "step_boundary_probe_2", Input: `{}`}},
			Hold:      func(hctx context.Context) { step2Hold(hctx) },
		},
		fake.Step{Deltas: []string{"all steps done"}},
	)

	srv := startTestServer(t, daemon.Options{
		StateDir:   stateDir,
		ConfigHome: configHome,
		Home:       home,
		Agent:      agent.Options{Provider: models, SuppressMemoryExtraction: true}, // count assertion covers primary steps only
	})
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(httpServer.Close)
	api, err := protocol.NewClient(httpServer.URL, protocol.WithClient(&http.Client{
		Transport: &bearerTransport{token: srv.LocalToken(), base: http.DefaultTransport},
	}))
	if err != nil {
		t.Fatalf("protocol.NewClient: %v", err)
	}

	ws, err := api.CreateWorkspace(ctx, &protocol.CreateWorkspaceRequest{Root: protocol.NewOptString(wsRoot)})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := api.CreateSession(ctx, &protocol.CreateSessionRequest{WorkspaceID: ws.ID})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	wsParams := protocol.ReloadConfigParams{WorkspaceID: protocol.OptID{Value: ws.ID, Set: true}}
	rev1, err := api.ReloadConfig(ctx, wsParams)
	if err != nil {
		t.Fatalf("initial ReloadConfig: %v", err)
	}

	var mu sync.Mutex
	var rev2 *protocol.ConfigRevision
	step1Hold = func(hctx context.Context) {
		if err := os.WriteFile(filepath.Join(wsRoot, "AGENTS.md"), []byte("ROOT RULES REV TWO\n"), 0o600); err != nil {
			t.Errorf("rewrite AGENTS.md: %v", err)
			return
		}
		if err := os.WriteFile(filepath.Join(configHome, "artemis.jsonc"),
			[]byte(`{"model":"fakeprov/model-a-v2#medium"}`), 0o600); err != nil {
			t.Errorf("rewrite artemis.jsonc: %v", err)
			return
		}
		loaded, loadErr := api.ReloadConfig(hctx, wsParams)
		if loadErr != nil {
			t.Errorf("ReloadConfig mid-turn: %v", loadErr)
			return
		}
		if _, err := api.UpdateSession(hctx, &protocol.UpdateSessionRequest{
			Agent: protocol.OptString{Value: "beta", Set: true},
		}, protocol.UpdateSessionParams{ID: session.ID}); err != nil {
			t.Errorf("UpdateSession mid-turn: %v", err)
			return
		}
		mu.Lock()
		rev2 = loaded
		mu.Unlock()
	}
	step2Hold = func(hctx context.Context) {
		if _, err := api.UpdateSession(hctx, &protocol.UpdateSessionRequest{
			Agent: protocol.OptString{Value: "", Set: true},
		}, protocol.UpdateSessionParams{ID: session.ID}); err != nil {
			t.Errorf("reset session agent mid-turn: %v", err)
		}
	}

	if _, err := api.CreatePrompt(ctx, &protocol.PromptRequest{
		Text:     protocol.OptString{Value: "start multi-step turn", Set: true},
		Delivery: protocol.OptInboxDelivery{Value: protocol.InboxDeliveryQueue, Set: true},
	}, protocol.CreatePromptParams{ID: session.ID}); err != nil {
		t.Fatalf("CreatePrompt: %v", err)
	}

	var last *protocol.SessionSync
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		snapshot, syncErr := api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: session.ID})
		if syncErr != nil {
			t.Fatalf("GetSessionSync: %v", syncErr)
		}
		last = snapshot
		if snapshot.Execution.Set && snapshot.Execution.Value.Status != protocol.ExecutionStatusRunning {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if last == nil || !last.Execution.Set || last.Execution.Value.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("session execution after multi-step turn = %+v, want succeeded", last)
	}
	if len(last.Inbox) != 0 {
		t.Errorf("session inbox after turn = %+v, want consumed item absent", last.Inbox)
	}

	mu.Lock()
	gotRev2 := rev2
	mu.Unlock()
	if gotRev2 == nil || gotRev2.Revision == "" || gotRev2.Revision == rev1.Revision {
		t.Fatalf("config revisions rev1=%q rev2=%+v, want a changed non-empty revision", rev1.Revision, gotRev2)
	}

	// Exclude background title requests, which are no-tool and may run after
	// the execution turns terminal.
	var reqs []provider.Request
	for _, req := range models.Requests() {
		if len(req.Tools) > 0 {
			reqs = append(reqs, req)
		}
	}
	if len(reqs) != 3 {
		t.Fatalf("primary provider requests = %d, want 3 steps", len(reqs))
	}
	hasTool := func(req provider.Request, name string) bool {
		for _, def := range req.Tools {
			if def.Name == name {
				return true
			}
		}
		return false
	}

	if reqs[0].Model != "fakeprov/model-a#low" || !strings.Contains(reqs[0].System, "ROOT RULES REV ONE") ||
		!hasTool(reqs[0], "bash") || !hasTool(reqs[0], "read") {
		t.Errorf("step 1 = model %q tools %d, want rev1 model, rev1 instructions, default profile tools",
			reqs[0].Model, len(reqs[0].Tools))
	}
	// The profile's thought level reaches the provider as the model variant
	// suffix (`#high`), never a separate per-request ReasoningEffort override.
	if reqs[1].Model != "fakeprov/agent-b#high" || reqs[1].Options.ReasoningEffort != "" ||
		!strings.Contains(reqs[1].System, "BETA AGENT PROMPT MARKER") ||
		!strings.Contains(reqs[1].System, "ROOT RULES REV TWO") ||
		strings.Contains(reqs[1].System, "ROOT RULES REV ONE") ||
		hasTool(reqs[1], "bash") || !hasTool(reqs[1], "read") {
		t.Errorf("step 2 did not pick up session agent beta, variant, instruction edit, and profile tools: model=%q effort=%q tools=%v system=%q",
			reqs[1].Model, reqs[1].Options.ReasoningEffort, reqs[1].Tools, reqs[1].System)
	}
	if reqs[2].Model != "fakeprov/model-a-v2#medium" ||
		!strings.Contains(reqs[2].System, "ROOT RULES REV TWO") ||
		strings.Contains(reqs[2].System, "BETA AGENT PROMPT MARKER") ||
		!hasTool(reqs[2], "bash") {
		t.Errorf("step 3 did not pick up reloaded config default model and restored default profile: model=%q", reqs[2].Model)
	}
}
