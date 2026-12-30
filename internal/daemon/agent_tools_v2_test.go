package daemon_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

// startPairHomeEnv is startPairEnv with Home returned for callers that need it.
func startPairHomeEnv(t *testing.T, steps ...fake.Step) (*pairEnv, string) {
	t.Helper()
	base := t.TempDir()
	configHome := filepath.Join(base, "config")
	home := filepath.Join(base, "home")
	for _, dir := range []string{configHome, home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(filepath.Join(configHome, "artemis.jsonc"), []byte(pairCatalogConfig), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	models := fake.New(steps...)
	srv := startTestServer(t, daemon.Options{
		StateDir:   filepath.Join(base, "state"),
		ConfigHome: configHome,
		Home:       home,
		Agent:      agent.Options{Provider: models},
	})
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(httpServer.Close)
	client := &http.Client{Transport: &bearerTransport{token: srv.LocalToken(), base: http.DefaultTransport}}
	api, err := protocol.NewClient(httpServer.URL, protocol.WithClient(client))
	if err != nil {
		t.Fatalf("protocol.NewClient: %v", err)
	}
	return &pairEnv{api: api, client: client, baseURL: httpServer.URL, configHome: configHome, models: models}, home
}

func (e *pairEnv) setSessionAgent(t *testing.T, sessionID protocol.ID, agentID string) {
	t.Helper()
	_, err := e.api.UpdateSession(context.Background(), &protocol.UpdateSessionRequest{
		Agent: protocol.NewOptString(agentID),
	}, protocol.UpdateSessionParams{ID: sessionID})
	if err != nil {
		t.Fatalf("UpdateSession agent %q: %v", agentID, err)
	}
}

// runV2Turn prompts once, waits until execution reaches succeeded without
// needing any permission reply, and returns the first primary model request
// for this prompt marker.
func runV2Turn(t *testing.T, env *pairEnv, sessionID protocol.ID, marker string) provider.Request {
	t.Helper()
	ctx := context.Background()
	if _, err := env.api.CreatePrompt(ctx, &protocol.PromptRequest{
		Text:     protocol.NewOptString(marker),
		Delivery: protocol.OptInboxDelivery{Value: protocol.InboxDeliveryQueue, Set: true},
	}, protocol.CreatePromptParams{ID: sessionID}); err != nil {
		t.Fatalf("CreatePrompt %q: %v", marker, err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		syncView, err := env.api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: sessionID})
		if err != nil {
			t.Fatalf("GetSessionSync: %v", err)
		}
		if syncView.Execution.Set {
			st := syncView.Execution.Value.Status
			if st == protocol.ExecutionStatusFailed || st == protocol.ExecutionStatusInterrupted {
				t.Fatalf("turn %q finished with status %s (want succeeded without blocking on permission asks)", marker, st)
			}
			if st == protocol.ExecutionStatusSucceeded {
				for _, r := range env.models.Requests() {
					if len(r.Tools) > 0 && lastMessageText(r) == marker {
						return r
					}
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("turn %q did not reach succeeded within budget", marker)
	return provider.Request{}
}

func sortedRequestToolNames(r provider.Request) []string {
	names := make([]string, 0, len(r.Tools))
	for _, tool := range r.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

func sortedJSONStrings(v any) ([]string, bool) {
	arr, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out, true
}

func hasRoleToolMessage(r provider.Request) bool {
	for _, m := range r.Messages {
		if m.Role == provider.RoleTool {
			return true
		}
	}
	return false
}

func requestToolTexts(r provider.Request) []string {
	var out []string
	for _, m := range r.Messages {
		if m.Role == provider.RoleTool {
			out = append(out, m.Text)
		}
	}
	return out
}

func TestAgentEffectiveToolsEqualRuntimeRequestTools(t *testing.T) {
	t.Parallel()
	env, _ := startPairHomeEnv(t)
	ws := env.workspace(t)

	status, body := env.raw(t, http.MethodGet, "/api/v1/workspaces/"+string(ws)+"/agents", "")
	if status != http.StatusOK {
		t.Fatalf("GET agents status = %d, body = %s", status, body)
	}
	var decoded struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode agents list: %v", err)
	}
	byID := map[string]map[string]any{}
	for _, item := range decoded.Items {
		id, _ := item["id"].(string)
		byID[id] = item
		if id == "plan" {
			t.Errorf("plan profile must not be listed after plan mode removal")
		}
	}
	if len(byID) != 3 {
		t.Fatalf("visible built-ins = %d (%v), want exactly build/general/explore", len(byID), byID)
	}

	full15 := []string{"CronCreate", "CronDelete", "CronList", "CronUpdate", "bash", "edit", "glob", "grep", "patch", "question", "read", "skill", "task", "todo", "write"}
	general13 := make([]string, 0, 13)
	for _, name := range full15 {
		if name != "question" && name != "task" {
			general13 = append(general13, name)
		}
	}
	cases := []struct {
		id        string
		mode      string
		allTools  bool
		wantTools []string
	}{
		{"build", "primary", true, full15},
		{"general", "subagent", false, general13},
		{"explore", "subagent", false, []string{"bash", "glob", "grep", "read"}},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			item, ok := byID[tc.id]
			if !ok {
				t.Fatalf("agent %q missing from listing", tc.id)
			}
			if item["mode"] != tc.mode {
				t.Errorf("wire mode = %v, want %s", item["mode"], tc.mode)
			}
			wireTools, ok := sortedJSONStrings(item["effectiveTools"])
			if !ok {
				t.Fatalf("effectiveTools missing or not string array: %#v", item["effectiveTools"])
			}
			allTools, ok := item["allTools"].(bool)
			if !ok || allTools != tc.allTools {
				t.Errorf("allTools = %v, want %v", item["allTools"], tc.allTools)
			}

			s := env.newSession(t, ws)
			env.setSessionAgent(t, s.ID, tc.id)
			req := runV2Turn(t, env, s.ID, "marker-tools-"+tc.id)
			reqTools := sortedRequestToolNames(req)

			wantSorted := append([]string(nil), tc.wantTools...)
			slices.Sort(wantSorted)
			if !slices.Equal(wireTools, reqTools) {
				t.Errorf("wire effectiveTools = %v, but runtime advertised to model = %v", wireTools, reqTools)
			}
			if !slices.Equal(reqTools, wantSorted) {
				t.Errorf("runtime advertised tools for %s = %v, want %v", tc.id, reqTools, wantSorted)
			}

			access, _ := item["toolAccess"].(map[string]any)
			switch tc.id {
			case "build":
				if access["edit"] != "allow" || access["CronCreate"] != "ask" {
					t.Errorf("build toolAccess edit=%v CronCreate=%v, want allow/ask", access["edit"], access["CronCreate"])
				}
				if _, present := item["tools"]; present {
					t.Errorf("build raw allowlist should be absent (nil Tools), got %v", item["tools"])
				}
			case "general":
				if !strings.HasPrefix(req.System, "You are Artemis, an interactive CLI tool") ||
					strings.Contains(req.System, "You are a focused subagent") {
					t.Errorf("general runtime system prompt must use aligned default prompt, got prefix %q", req.System[:min(len(req.System), 100)])
				}
			case "explore":
				if len(access) != 4 || access["read"] != "allow" || access["glob"] != "allow" || access["grep"] != "allow" || access["bash"] != "allow" {
					t.Errorf("explore toolAccess = %v, want read/glob/grep/bash allow", access)
				}
				if !strings.Contains(req.System, "- Use Bash for file operations like copying, moving, or listing directory contents") {
					t.Errorf("explore runtime system prompt missing v1.19.4 Use Bash line")
				}
				if !strings.Contains(req.System, "<env>") {
					t.Errorf("explore runtime system prompt missing outer <env> block")
				}
			}
		})
	}
}

// TestExploreRuntimeRulesAllowBashDenyWriteAndTask drives real tool execution
// under explore's v1.19.4-aligned rules: bash is advertised and executes, while
// write and task are not advertised and are rejected as unknown tools without
// writing files or spawning child sessions.
func TestExploreRuntimeRulesAllowBashDenyWriteAndTask(t *testing.T) {
	t.Parallel()
	steps := make([]fake.Step, 2)
	env, _ := startPairHomeEnv(t, steps...)
	ws := env.workspace(t)
	wsInfo, err := env.api.GetWorkspace(context.Background(), protocol.GetWorkspaceParams{ID: ws})
	if err != nil {
		t.Fatalf("GetWorkspace: %v", err)
	}
	wsRoot := wsInfo.Root
	exploreBashFile := filepath.Join(wsRoot, "explore-bash-created.txt")
	exploreWriteFile := filepath.Join(wsRoot, "explore-write-forbidden.txt")

	mustInput := func(v map[string]any) string {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal input: %v", err)
		}
		return string(data)
	}
	steps[0] = fake.Step{ToolCalls: []provider.ToolCall{
		{ID: "e_bash", Name: "bash", Input: mustInput(map[string]any{"command": "echo explore-bash-ran > \"" + exploreBashFile + "\""})},
		{ID: "e_wr", Name: "write", Input: mustInput(map[string]any{"path": exploreWriteFile, "content": "bad"})},
		{ID: "e_sub", Name: "task", Input: mustInput(map[string]any{"agent": "general", "description": "nested", "prompt": "no"})},
	}}
	steps[1] = fake.Step{Deltas: []string{"explore finished"}}

	env.models.Route = func(req provider.Request) int {
		if len(req.Tools) == 0 {
			return -1
		}
		if hasRoleToolMessage(req) {
			return 1
		}
		return 0
	}

	sExplore := env.newSession(t, ws)
	env.setSessionAgent(t, sExplore.ID, "explore")
	firstExplore := runV2Turn(t, env, sExplore.ID, "explore-runtime-check")
	wantExploreAdvertised := []string{"bash", "glob", "grep", "read"}
	if got := sortedRequestToolNames(firstExplore); !slices.Equal(got, wantExploreAdvertised) {
		t.Fatalf("explore advertised = %v, want %v", got, wantExploreAdvertised)
	}

	allReqs := env.models.Requests()
	foundFollow := false
	for i := len(allReqs) - 1; i >= 0; i-- {
		r := allReqs[i]
		if len(r.Tools) == 0 || !hasRoleToolMessage(r) {
			continue
		}
		texts := requestToolTexts(r)
		if len(texts) != 3 {
			continue
		}
		foundFollow = true
		joined := strings.Join(texts, "\n---\n")
		if !strings.Contains(joined, "Unknown tool: write") || !strings.Contains(joined, "Unknown tool: task") {
			t.Errorf("explore write/task rejections missing in tool texts: %q", texts)
		}
		if strings.Contains(joined, "Unknown tool: bash") {
			t.Errorf("explore bash was rejected as unknown despite being allowed: %q", texts)
		}
		break
	}
	if !foundFollow {
		t.Fatal("explore follow-up model request with 3 tool results not found")
	}

	data, err := os.ReadFile(exploreBashFile)
	if err != nil {
		t.Fatalf("explore bash tool did not execute (file missing): %v", err)
	}
	if strings.TrimSpace(string(data)) != "explore-bash-ran" {
		t.Errorf("explore bash output file content = %q, want explore-bash-ran", string(data))
	}
	if _, err := os.Stat(exploreWriteFile); !os.IsNotExist(err) {
		t.Errorf("explore write tool created forbidden file: stat err = %v", err)
	}
}
