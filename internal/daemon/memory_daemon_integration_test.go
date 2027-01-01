package daemon_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

type memoryDaemonRouter struct {
	main    provider.Provider
	extract provider.Provider
}

func isMemoryExtractStream(req provider.Request) bool {
	for _, m := range req.Messages {
		if strings.HasPrefix(strings.TrimSpace(m.Text), "You are now acting as the memory extraction subagent.") {
			return true
		}
	}
	return false
}

func (r memoryDaemonRouter) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if isMemoryExtractStream(req) {
		return r.extract.Stream(ctx, req)
	}
	return r.main.Stream(ctx, req)
}

// Invariant (real daemon wiring, not hand-built TurnContext): root sessions get
// `# Memory` in system and `<untrusted-...>` index tail; background extraction
// runs automatically on default options (no Suppress flag), selects the lowest
// declared variant (`local/big#low-eff`) with maxOutputTokens <= 5000, writes
// facts that appear in the NEXT step's tail index without touching system bytes,
// and SessionSync (the wire payload clients project from) has zero memory
// index bubbles or synthetic user messages.
func TestDaemonMemoryEndToEndInjectionExtractionAndWireCleanliness(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	configHome := filepath.Join(base, "config")
	home := filepath.Join(base, "home")
	wsRoot := filepath.Join(base, "ws")
	for _, d := range []string{configHome, home, wsRoot} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := `{
  "model": "local/big#high-eff",
  "providers": {
    "local": {
      "name": "Local",
      "protocol": "openai-chat",
      "baseURL": "http://127.0.0.1:9/v1",
      "auth": {"type": "none"},
      "models": {
        "big": {
          "name": "Big",
          "limit": {"context": 131072, "output": 8000},
          "variants": [
            {"id": "low-eff", "settings": {"reasoningEffort": "low"}},
            {"id": "high-eff", "settings": {"reasoningEffort": "high"}}
          ]
        }
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(configHome, "artemis.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	// Compute canonical roots up front (stateDir known); EnsureRoot matches daemon's.
	mainFake := fake.New(fake.Step{Deltas: []string{"first main answer"}})

	// Workspace must exist before computing its project root, but user root
	// extraction target only depends on stateDir (not workspace ID).
	userRoot := memory.CanonicalScopeRoots(memory.RootsFor(stateDir, "placeholder")).User
	extractTarget := filepath.Join(userRoot, "daemon-extracted.md")
	writeInput, err := json.Marshal(map[string]string{
		"path": extractTarget,
		"content": "---\nname: daemon-extracted\ndescription: Extracted daemon cross-project hook\nmetadata:\n  type: feedback\n---\n" +
			"[Current Memory]\nExtracted daemon cross-project rule.\n\n[Memory History]\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	extractFake := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{ID: "ext-write-1", Name: "write", Input: string(writeInput)}}, Finish: "tool_use"},
		fake.Step{Deltas: []string{"Nothing to save."}},
	)

	srv := startTestServer(t, daemon.Options{
		StateDir:   stateDir,
		ConfigHome: configHome,
		Home:       home,
		Agent:      agent.Options{Provider: memoryDaemonRouter{main: mainFake, extract: extractFake}},
	})
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(httpServer.Close)
	api, err := protocol.NewClient(httpServer.URL, protocol.WithClient(&http.Client{
		Transport: &bearerTransport{token: srv.LocalToken(), base: http.DefaultTransport},
	}))
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	ws, err := api.CreateWorkspace(ctx, &protocol.CreateWorkspaceRequest{Root: protocol.NewOptString(wsRoot)})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	// Verify the user root computed with placeholder matches the real canonical user root.
	roots := memory.CanonicalScopeRoots(memory.RootsFor(stateDir, string(ws.ID)))
	if roots.User != userRoot {
		t.Fatalf("user root mismatch: %q vs %q", roots.User, userRoot)
	}
	projectRoot := roots.Project

	// Seed project fact + index before session starts.
	seedContent := "---\nname: seed\ndescription: Seed project hook\nmetadata:\n  type: project\n---\n[Current Memory]\nSeed rule body.\n\n[Memory History]\n"
	if err := memory.EnsureRoot(projectRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectRoot, "seed.md"), []byte(seedContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.NewStore().Reconcile(ctx, projectRoot); err != nil {
		t.Fatal(err)
	}

	session, err := api.CreateSession(ctx, &protocol.CreateSessionRequest{WorkspaceID: ws.ID})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	mainLoopReqs := func() []provider.Request {
		var out []provider.Request
		for _, r := range mainFake.Requests() {
			if strings.Contains(r.System, "# Memory") && !isMemoryExtractStream(r) {
				out = append(out, r)
			}
		}
		return out
	}
	waitMainSucceeded := func(turnNum int) {
		t.Helper()
		deadline := time.Now().Add(25 * time.Second)
		for time.Now().Before(deadline) {
			sync, serr := api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: session.ID})
			if serr == nil && sync.Execution.Set && sync.Execution.Value.Status == protocol.ExecutionStatusSucceeded &&
				len(sync.Messages) >= 2*turnNum && len(mainLoopReqs()) >= turnNum {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("turn %d did not reach succeeded (mainLoopReqs=%d)", turnNum, len(mainLoopReqs()))
	}

	_, err = api.CreatePrompt(ctx, &protocol.PromptRequest{
		Text:     protocol.OptString{Value: "请记住这个跨项目的简洁回答约定并长期保存", Set: true},
		Delivery: protocol.OptInboxDelivery{Value: protocol.InboxDeliveryQueue, Set: true},
	}, protocol.CreatePromptParams{ID: session.ID})
	if err != nil {
		t.Fatalf("CreatePrompt 1: %v", err)
	}
	waitMainSucceeded(1)
	// Wait for real background extraction to write fact + user MEMORY.md.
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		b, rerr := os.ReadFile(filepath.Join(userRoot, "MEMORY.md"))
		if rerr == nil && strings.Contains(string(b), "daemon-extracted.md") {
			if _, ferr := os.Stat(extractTarget); ferr == nil {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if b, err := os.ReadFile(extractTarget); err != nil || !strings.Contains(string(b), "Extracted daemon cross-project rule.") {
		t.Fatalf("daemon background extraction did not write valid user fact: err=%v body=%q", err, b)
	}

	_, err = api.CreatePrompt(ctx, &protocol.PromptRequest{
		Text:     protocol.OptString{Value: "继续回答第二个问题以验证新索引出现在尾部", Set: true},
		Delivery: protocol.OptInboxDelivery{Value: protocol.InboxDeliveryQueue, Set: true},
	}, protocol.CreatePromptParams{ID: session.ID})
	if err != nil {
		t.Fatalf("CreatePrompt 2: %v", err)
	}
	waitMainSucceeded(2)

	// Collect main loop requests (have `# Memory` in system, not extraction).
	mainLoop := mainLoopReqs()
	if len(mainLoop) < 2 {
		t.Fatalf("expected >=2 main-loop requests with # Memory, got %d (total main %d)", len(mainLoop), mainFake.Calls())
	}
	firstMain, lastMain := mainLoop[0], mainLoop[len(mainLoop)-1]
	if !strings.Contains(firstMain.System, "# Memory") {
		t.Fatal("first main system prompt lacks # Memory")
	}
	if firstTail := lastMemoryUserText(firstMain); !strings.Contains(firstTail, "Seed project hook") || !strings.Contains(firstTail, "<untrusted-") {
		t.Fatalf("first main tail missing seeded untrusted index: %q", firstTail)
	}
	if lastMain.System != firstMain.System {
		t.Fatal("main system prompt bytes changed after background extraction updated index")
	}
	if lastTail := lastMemoryUserText(lastMain); !strings.Contains(lastTail, "Extracted daemon cross-project hook") {
		t.Fatalf("second main tail did not pick up background-extracted user index: %q", lastTail)
	}

	// Extraction first request: lowest declared variant + output cap <= 5000.
	extReqs := extractFake.Requests()
	if len(extReqs) == 0 {
		t.Fatal("extract provider never called")
	}
	if !strings.HasSuffix(extReqs[0].Model, "#low-eff") {
		t.Fatalf("extraction model = %q, want lowest declared variant suffix #low-eff", extReqs[0].Model)
	}
	if extReqs[0].MaxOutputTokens <= 0 || extReqs[0].MaxOutputTokens > 5000 {
		t.Fatalf("extraction MaxOutputTokens = %d, want (0, 5000]", extReqs[0].MaxOutputTokens)
	}

	// Wire SessionSync: exactly 2 user + 2 assistant messages, none carrying memory index.
	sync, err := api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: session.ID})
	if err != nil {
		t.Fatalf("GetSessionSync: %v", err)
	}
	roleUserCount := 0
	for _, m := range sync.Messages {
		if m.Role == protocol.MessageRoleUser {
			roleUserCount++
		}
		if strings.Contains(m.Text, "<untrusted-") || strings.Contains(m.Text, "Contents of ") && strings.Contains(m.Text, "MEMORY.md") {
			t.Fatalf("wire SessionSync message leaked memory index bubble: role=%s text=%q", m.Role, m.Text[:min(200, len(m.Text))])
		}
	}
	if roleUserCount != 2 || len(sync.Messages) != 4 {
		t.Fatalf("wire SessionSync message shape = total %d user %d, want 4 total 2 user (no synthetic memory messages)", len(sync.Messages), roleUserCount)
	}
}

func lastMemoryUserText(r provider.Request) string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i].Role == provider.RoleUser {
			return r.Messages[i].Text
		}
	}
	return ""
}
