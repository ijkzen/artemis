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
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

// startPairHomeEnv is startPairEnv with Home returned so tests can locate
// profile paths derived from Home (such as PlanDirectory) and pre-seed them.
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

// TestAgentEffectiveToolsEqualRuntimeRequestTools proves on a live server
// that AgentDefinition.effectiveTools (and allTools/toolAccess/mode) match
// what an actual non-automation turn of that built-in profile sends to the
// provider — display equals runtime, not raw allowlist guesswork.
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
	}
	if len(byID) != 4 {
		t.Fatalf("visible built-ins = %d (%v), want exactly build/plan/general/explore", len(byID), byID)
	}

	full15 := []string{"CronCreate", "CronDelete", "CronList", "CronUpdate", "edit", "glob", "grep", "patch", "question", "read", "shell", "skill", "subagent", "todo", "write"}
	general13 := make([]string, 0, 13)
	for _, name := range full15 {
		if name != "question" && name != "subagent" {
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
		{"plan", "primary", true, full15},
		{"general", "subagent", false, general13},
		{"explore", "subagent", false, []string{"glob", "grep", "read"}},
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
				t.Errorf("runtime advertised tools for %s = %v, want V2 set %v", tc.id, reqTools, wantSorted)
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
			case "plan":
				if access["edit"] != "partial" || access["write"] != "partial" || access["patch"] != "partial" {
					t.Errorf("plan edit-family toolAccess = %v/%v/%v, want partial (plan-dir only)", access["edit"], access["write"], access["patch"])
				}
				if access["shell"] != "allow" {
					t.Errorf("plan shell toolAccess = %v, want allow", access["shell"])
				}
			case "explore":
				if len(access) != 3 || access["read"] != "allow" || access["glob"] != "allow" || access["grep"] != "allow" {
					t.Errorf("explore toolAccess = %v, want only read/glob/grep allow", access)
				}
			}
		})
	}
}

// TestPlanAndExploreRuntimeRulesFollowV2 drives real tool execution under the
// V2-aligned rules: Plan writes only inside PlanDirectory, reports V2's
// outside-plan message on rule-denied writes, and runs shell without an ask;
// Explore advertises only glob/grep/read and rejects emitted shell/write/
// subagent calls without executing them.
func TestPlanAndExploreRuntimeRulesFollowV2(t *testing.T) {
	t.Parallel()
	steps := make([]fake.Step, 4)
	env, home := startPairHomeEnv(t, steps...)
	ws := env.workspace(t)
	wsInfo, err := env.api.GetWorkspace(context.Background(), protocol.GetWorkspaceParams{ID: ws})
	if err != nil {
		t.Fatalf("GetWorkspace: %v", err)
	}
	wsRoot := wsInfo.Root
	planDir := definition.PlanDirectory(home)
	if err := os.MkdirAll(planDir, 0o700); err != nil {
		t.Fatalf("mkdir planDir: %v", err)
	}
	outsideAbs := filepath.Join(wsRoot, "outside-plan.txt")
	insideAbs := filepath.Join(planDir, "note.md")
	exploreShellFile := filepath.Join(wsRoot, "explore-shell-file")
	exploreWriteFile := filepath.Join(wsRoot, "explore-write.txt")

	mustInput := func(v map[string]any) string {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal input: %v", err)
		}
		return string(data)
	}
	steps[0] = fake.Step{ToolCalls: []provider.ToolCall{
		{ID: "c_out", Name: "write", Input: mustInput(map[string]any{"path": outsideAbs, "content": "must not land"})},
		{ID: "c_in", Name: "write", Input: mustInput(map[string]any{"path": insideAbs, "content": "plan body"})},
		{ID: "c_sh", Name: "shell", Input: mustInput(map[string]any{"command": "echo v2-plan-shell-ok"})},
	}}
	steps[1] = fake.Step{Deltas: []string{"plan finished"}}
	steps[2] = fake.Step{ToolCalls: []provider.ToolCall{
		{ID: "e_sh", Name: "shell", Input: mustInput(map[string]any{"command": "touch " + exploreShellFile})},
		{ID: "e_wr", Name: "write", Input: mustInput(map[string]any{"path": exploreWriteFile, "content": "bad"})},
		{ID: "e_sub", Name: "subagent", Input: mustInput(map[string]any{"agent": "general", "description": "nested", "prompt": "no"})},
	}}
	steps[3] = fake.Step{Deltas: []string{"explore finished"}}

	env.models.Route = func(req provider.Request) int {
		if len(req.Tools) == 0 {
			return -1
		}
		hasTool := false
		for _, m := range req.Messages {
			if m.Role == provider.RoleTool {
				hasTool = true
				break
			}
		}
		for _, m := range req.Messages {
			if m.Role != provider.RoleUser {
				continue
			}
			switch m.Text {
			case "plan-v2-check":
				if hasTool {
					return 1
				}
				return 0
			case "explore-v2-check":
				if hasTool {
					return 3
				}
				return 2
			}
		}
		return -1
	}

	// Plan turn: reaches succeeded without answering any permission prompt.
	sPlan := env.newSession(t, ws)
	env.setSessionAgent(t, sPlan.ID, "plan")
	runV2Turn(t, env, sPlan.ID, "plan-v2-check")

	var planFollow *provider.Request
	allReqs := env.models.Requests()
	for i := len(allReqs) - 1; i >= 0; i-- {
		r := allReqs[i]
		if len(r.Tools) > 0 && hasRoleToolMessage(r) && lastMessageText(r) != "plan finished" {
			texts := requestToolTexts(r)
			if len(texts) == 3 {
				rr := r
				planFollow = &rr
				break
			}
		}
	}
	if planFollow == nil {
		t.Fatal("plan follow-up model request with 3 tool results not found")
	}
	toolTexts := requestToolTexts(*planFollow)
	wantBlockedMsg := "Cannot use write to modify files outside the Plan directory: " + planDir
	foundBlocked, foundShellOut := false, false
	for _, text := range toolTexts {
		if text == wantBlockedMsg {
			foundBlocked = true
		}
		if strings.Contains(text, "v2-plan-shell-ok") {
			foundShellOut = true
		}
	}
	if !foundBlocked {
		t.Errorf("missing V2 outside-plan error %q in tool results %q", wantBlockedMsg, toolTexts)
	}
	if !foundShellOut {
		t.Errorf("plan shell did not run freely (missing echo output) in %q", toolTexts)
	}
	if _, err := os.Stat(outsideAbs); !os.IsNotExist(err) {
		t.Errorf("plan modified file outside plan directory: stat err = %v", err)
	}
	planBytes, err := os.ReadFile(insideAbs)
	if err != nil || string(planBytes) != "plan body" {
		t.Errorf("plan-dir file content = %q, err = %v, want written 'plan body'", string(planBytes), err)
	}

	// Explore turn: only glob/grep/read advertised; emitted other tools rejected.
	sExplore := env.newSession(t, ws)
	env.setSessionAgent(t, sExplore.ID, "explore")
	firstExplore := runV2Turn(t, env, sExplore.ID, "explore-v2-check")
	wantExploreAdvertised := []string{"glob", "grep", "read"}
	if got := sortedRequestToolNames(firstExplore); !slices.Equal(got, wantExploreAdvertised) {
		t.Fatalf("explore advertised = %v, want %v", got, wantExploreAdvertised)
	}
	allReqs = env.models.Requests()
	foundExploreReject := false
	for i := len(allReqs) - 1; i >= 0; i-- {
		r := allReqs[i]
		if len(r.Tools) == 0 || !hasRoleToolMessage(r) {
			continue
		}
		texts := requestToolTexts(r)
		if len(texts) != 3 {
			continue
		}
		slices.Sort(texts)
		wantReject := []string{"Unknown tool: shell", "Unknown tool: subagent", "Unknown tool: write"}
		slices.Sort(wantReject)
		if slices.Equal(texts, wantReject) {
			foundExploreReject = true
			break
		}
	}
	if !foundExploreReject {
		t.Errorf("explore tool rejections did not match unknown_tool for shell/subagent/write")
	}
	for _, path := range []string{exploreShellFile, exploreWriteFile} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("explore created forbidden file %s: stat err = %v", path, err)
		}
	}
}
