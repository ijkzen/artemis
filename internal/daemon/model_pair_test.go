package daemon_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

// pairCatalogConfig declares three distinguishing local models behind a
// no-auth provider: alpha (low/high), beta (low/high), and lowonly (low only).
// Model references carry variant IDs through the real catalog resolver.
const pairCatalogConfig = `{
  "model": "local/alpha",
  "providers": {
    "local": {
      "name": "Local",
      "protocol": "openai-chat",
      "baseURL": "http://127.0.0.1:9/v1",
      "auth": {"type": "none"},
      "models": {
        "alpha": {
          "name": "Alpha",
          "limit": {"context": 131072, "output": 2048},
          "variants": [
            {"id": "low", "settings": {"reasoningEffort": "low"}},
            {"id": "high", "settings": {"reasoningEffort": "high"}}
          ]
        },
        "beta": {
          "name": "Beta",
          "limit": {"context": 131072, "output": 2048},
          "variants": [
            {"id": "low", "settings": {"reasoningEffort": "low"}},
            {"id": "high", "settings": {"reasoningEffort": "high"}}
          ]
        },
        "lowonly": {
          "name": "LowOnly",
          "limit": {"context": 131072, "output": 2048},
          "variants": [
            {"id": "low", "settings": {"reasoningEffort": "low"}}
          ]
        }
      }
    }
  }
}`

type pairEnv struct {
	api        *protocol.Client
	client     *http.Client
	baseURL    string
	configHome string
	models     *fake.Provider
}

func startPairEnv(t *testing.T, steps ...fake.Step) *pairEnv {
	t.Helper()
	base := t.TempDir()
	configHome := filepath.Join(base, "config")
	home := filepath.Join(base, "home")
	for _, dir := range []string{configHome, home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	// Write artemis.jsonc because SetAgentOverride splices into artemis.jsonc;
	// starting from a separate artemis.json could shadow or be shadowed.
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
	return &pairEnv{api: api, client: client, baseURL: httpServer.URL, configHome: configHome, models: models}
}

func (e *pairEnv) workspace(t *testing.T) protocol.ID {
	t.Helper()
	ws, err := e.api.CreateWorkspace(context.Background(), &protocol.CreateWorkspaceRequest{Root: protocol.NewOptString(t.TempDir())})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	return ws.ID
}

func (e *pairEnv) raw(t *testing.T, method, path, body string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, e.baseURL+path, reader)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, data
}

func (e *pairEnv) newSession(t *testing.T, ws protocol.ID) *protocol.Session {
	t.Helper()
	s, err := e.api.CreateSession(context.Background(), &protocol.CreateSessionRequest{WorkspaceID: ws})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return s
}

func (e *pairEnv) getSession(t *testing.T, id protocol.ID) *protocol.Session {
	t.Helper()
	s, err := e.api.GetSession(context.Background(), protocol.GetSessionParams{ID: id})
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	return s
}

func (e *pairEnv) workspaceModel(t *testing.T, ws protocol.ID) string {
	t.Helper()
	w, err := e.api.GetWorkspace(context.Background(), protocol.GetWorkspaceParams{ID: ws})
	if err != nil {
		t.Fatalf("GetWorkspace: %v", err)
	}
	return w.Model.Or("")
}

func (e *pairEnv) patchModel(t *testing.T, sessionID protocol.ID, model string) {
	t.Helper()
	_, err := e.api.UpdateSession(context.Background(), &protocol.UpdateSessionRequest{
		Model: protocol.NewOptString(model),
	}, protocol.UpdateSessionParams{ID: sessionID})
	if err != nil {
		t.Fatalf("UpdateSession model %q: %v", model, err)
	}
}

func lastMessageText(req provider.Request) string {
	if len(req.Messages) == 0 {
		return ""
	}
	return req.Messages[len(req.Messages)-1].Text
}

func (e *pairEnv) primaryRequestsMatching(match func(provider.Request) bool) []provider.Request {
	var out []provider.Request
	for _, req := range e.models.Requests() {
		if len(req.Tools) > 0 && match(req) {
			out = append(out, req)
		}
	}
	return out
}

// runTurn prompts a session once and returns its first primary request (the
// one whose last message is the prompt marker) after the execution succeeds.
func (e *pairEnv) runTurn(t *testing.T, sessionID protocol.ID, marker string) provider.Request {
	t.Helper()
	ctx := context.Background()
	if _, err := e.api.CreatePrompt(ctx, &protocol.PromptRequest{
		Text:     protocol.NewOptString(marker),
		Delivery: protocol.OptInboxDelivery{Value: protocol.InboxDeliveryQueue, Set: true},
	}, protocol.CreatePromptParams{ID: sessionID}); err != nil {
		t.Fatalf("CreatePrompt: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		syncView, err := e.api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: sessionID})
		if err != nil {
			t.Fatalf("GetSessionSync: %v", err)
		}
		if syncView.Execution.Set {
			st := syncView.Execution.Value.Status
			if st == protocol.ExecutionStatusFailed || st == protocol.ExecutionStatusInterrupted {
				t.Fatalf("execution finished for session %s: %+v", sessionID, syncView.Execution.Value)
			}
			if st == protocol.ExecutionStatusSucceeded {
				if reqs := e.primaryRequestsMatching(func(r provider.Request) bool {
					return lastMessageText(r) == marker
				}); len(reqs) > 0 {
					return reqs[0]
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("turn did not complete with primary request for marker %q", marker)
	return provider.Request{}
}

// TestManualPairProjectMemoryAndHistoryIsolation drives the full HTTP +
// runtime path for the user's pair rules: agent default pair applies only to
// an untouched session; a manual pick wins as one pair and updates the
// project's remembered pair; new sessions seed that remembered pair; and
// existing sessions never move when later manual picks happen.
func TestManualPairProjectMemoryAndHistoryIsolation(t *testing.T) {
	t.Parallel()
	env := startPairEnv(t)
	ws := env.workspace(t)
	env.models.Route = func(req provider.Request) int {
		if len(req.Tools) == 0 {
			return -1
		}
		return 0 // any route index past empty steps yields the zero text step
	}

	// Give Build a configured default pair alpha + high thought level.
	status, body := env.raw(t, http.MethodPatch, "/api/v1/workspaces/"+string(ws)+"/agents/build",
		`{"model":"local/alpha","thoughtLevel":"high"}`)
	if status != http.StatusOK {
		t.Fatalf("PATCH build override status = %d, body = %s", status, body)
	}

	// Untouched historical session before any manual model pick in the project.
	sEmpty := env.newSession(t, ws)
	if sEmpty.Model.Or("") != "" {
		t.Fatalf("new session before manual picks seeded model = %q, want empty", sEmpty.Model.Or(""))
	}

	// Manual pick on another session: beta at level high.
	sFirst := env.newSession(t, ws)
	env.patchModel(t, sFirst.ID, "local/beta#high")
	if got := env.workspaceModel(t, ws); got != "local/beta#high" {
		t.Fatalf("project remembered model after manual PATCH = %q, want local/beta#high", got)
	}

	// Next new session starts with that pair already on session.model.
	sSeeded := env.newSession(t, ws)
	if got := sSeeded.Model.Or(""); got != "local/beta#high" {
		t.Fatalf("new session seeded model = %q, want local/beta#high", got)
	}

	// A later manual pick of a bare model (default level) replaces the pair,
	// dropping the old #high level.
	env.patchModel(t, sFirst.ID, "local/lowonly")
	if got := env.workspaceModel(t, ws); got != "local/lowonly" {
		t.Fatalf("project remembered pair after default-level pick = %q, want local/lowonly", got)
	}
	sThird := env.newSession(t, ws)
	if got := sThird.Model.Or(""); got != "local/lowonly" {
		t.Fatalf("next new session pair = %q, want local/lowonly", got)
	}

	// Existing sessions' stored selections never moved.
	if got := env.getSession(t, sEmpty.ID).Model.Or(""); got != "" {
		t.Errorf("untouched historical session model changed to %q, want still empty", got)
	}
	if got := env.getSession(t, sSeeded.ID).Model.Or(""); got != "local/beta#high" {
		t.Errorf("seeded session model drifted to %q after a later pick, want local/beta#high", got)
	}

	// Runtime turn requests prove the pair reaching the provider layer:
	// model reference carries exactly the winning pair's #variant and the
	// per-request Options never layers an independent ReasoningEffort.
	reqEmpty := env.runTurn(t, sEmpty.ID, "turn-empty")
	if reqEmpty.Model != "local/alpha#high" || reqEmpty.Options.ReasoningEffort != "" {
		t.Errorf("untouched session request model = %q effort = %q, want agent default pair local/alpha#high and no overlay",
			reqEmpty.Model, reqEmpty.Options.ReasoningEffort)
	}
	// Same base model as agent default, but manually chosen at default level:
	// profile thoughtLevel "high" must not attach.
	env.patchModel(t, sEmpty.ID, "local/alpha")
	// Run the second turn on sEmpty and find its request by model + message.
	if _, err := env.api.CreatePrompt(context.Background(), &protocol.PromptRequest{
		Text:     protocol.NewOptString("turn-manual-same-base"),
		Delivery: protocol.OptInboxDelivery{Value: protocol.InboxDeliveryQueue, Set: true},
	}, protocol.CreatePromptParams{ID: sEmpty.ID}); err != nil {
		t.Fatalf("CreatePrompt second: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	var reqManual provider.Request
	for time.Now().Before(deadline) {
		reqs := env.primaryRequestsMatching(func(r provider.Request) bool {
			return r.Model == "local/alpha" && strings.Contains(r.Messages[len(r.Messages)-1].Text, "turn-manual-same-base")
		})
		if len(reqs) > 0 {
			reqManual = reqs[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if reqManual.Model != "local/alpha" || reqManual.Options.ReasoningEffort != "" {
		t.Errorf("manual bare model request = %q effort %q, want bare local/alpha without profile thoughtLevel", reqManual.Model, reqManual.Options.ReasoningEffort)
	}

	// Turn on sThird (created seeded with project pair local/lowonly).
	// Prompt marker is found in the user message (role user), not tool result.
	if _, err := env.api.CreatePrompt(context.Background(), &protocol.PromptRequest{
		Text:     protocol.NewOptString("turn-third"),
		Delivery: protocol.OptInboxDelivery{Value: protocol.InboxDeliveryQueue, Set: true},
	}, protocol.CreatePromptParams{ID: sThird.ID}); err != nil {
		t.Fatalf("CreatePrompt third: %v", err)
	}
	deadline = time.Now().Add(20 * time.Second)
	var reqThird provider.Request
	for time.Now().Before(deadline) {
		reqs := env.primaryRequestsMatching(func(r provider.Request) bool {
			return len(r.Messages) > 0 && r.Messages[0].Role == provider.RoleUser && r.Messages[0].Text == "turn-third"
		})
		if len(reqs) > 0 {
			reqThird = reqs[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if reqThird.Model != "local/lowonly" || reqThird.Options.ReasoningEffort != "" {
		t.Errorf("new session request = %q effort %q, want project pair local/lowonly and no effort overlay", reqThird.Model, reqThird.Options.ReasoningEffort)
	}
}

// TestModelPairWriteValidationAndCoupledClear proves model and thought level
// are validated as one pair at every write boundary and cleared together.
func TestModelPairWriteValidationAndCoupledClear(t *testing.T) {
	t.Parallel()
	env := startPairEnv(t)
	ws := env.workspace(t)
	wsPath := "/api/v1/workspaces/" + string(ws)

	// lowonly does not offer variant high -> rejected, remembered pair untouched.
	status, body := env.raw(t, http.MethodPut, wsPath+"/model", `{"model":"local/lowonly#high"}`)
	if status != http.StatusBadRequest || decodeErrorCode(t, body) != "model_variant_unavailable" {
		t.Fatalf("PUT workspace model with foreign variant = %d (%s), want 400 model_variant_unavailable", status, body)
	}
	if got := env.workspaceModel(t, ws); got != "" {
		t.Errorf("rejected workspace model persisted anyway: %q", got)
	}

	status, body = env.raw(t, http.MethodPut, wsPath+"/model", `{"model":"local/alpha#high"}`)
	if status != http.StatusOK {
		t.Fatalf("PUT valid workspace pair = %d (%s)", status, body)
	}
	s := env.newSession(t, ws)
	if got := env.getSession(t, s.ID).Model.Or(""); got != "local/alpha#high" {
		t.Fatalf("session seeded from PUT workspace pair = %q, want local/alpha#high", got)
	}

	// Clearing workspace pair leaves the already-created session untouched.
	status, _ = env.raw(t, http.MethodPut, wsPath+"/model", `{"model":""}`)
	if status != http.StatusOK {
		t.Fatalf("clear workspace model status = %d", status)
	}
	if got := env.getSession(t, s.ID).Model.Or(""); got != "local/alpha#high" {
		t.Errorf("clearing project pair touched existing session: model = %q", got)
	}

	// Agent override write: mismatched pair rejected without side effects.
	status, body = env.raw(t, http.MethodPatch, wsPath+"/agents/build",
		`{"model":"local/lowonly","thoughtLevel":"high"}`)
	if status != http.StatusBadRequest || decodeErrorCode(t, body) != "model_variant_unavailable" {
		t.Fatalf("PATCH build mismatched pair = %d (%s), want 400 model_variant_unavailable", status, body)
	}

	// Valid pair writes, then clearing only model also clears thoughtLevel on
	// disk in artemis.jsonc.
	status, body = env.raw(t, http.MethodPatch, wsPath+"/agents/build",
		`{"model":"local/alpha","thoughtLevel":"high"}`)
	if status != http.StatusOK {
		t.Fatalf("PATCH valid build pair = %d (%s)", status, body)
	}
	// Patching only thoughtLevel preserves the model (coupled merge, not wipe).
	status, body = env.raw(t, http.MethodPatch, wsPath+"/agents/build", `{"thoughtLevel":"low"}`)
	if status != http.StatusOK {
		t.Fatalf("PATCH thoughtLevel only = %d (%s)", status, body)
	}
	var patched struct {
		Model        string `json:"model"`
		ThoughtLevel string `json:"thoughtLevel"`
	}
	if err := json.Unmarshal(body, &patched); err != nil {
		t.Fatalf("decode patched agent: %v", err)
	}
	if patched.Model != "local/alpha" || patched.ThoughtLevel != "low" {
		t.Errorf("thoughtLevel-only patch = %+v, want model kept local/alpha and level low", patched)
	}

	status, body = env.raw(t, http.MethodPatch, wsPath+"/agents/build", `{"model":""}`)
	if status != http.StatusOK {
		t.Fatalf("clear model PATCH = %d (%s)", status, body)
	}
	patched = struct {
		Model        string `json:"model"`
		ThoughtLevel string `json:"thoughtLevel"`
	}{}
	_ = json.Unmarshal(body, &patched)
	if patched.Model != "" || patched.ThoughtLevel != "" {
		t.Errorf("clearing model left thoughtLevel behind in response: %+v", patched)
	}
	rawConfig, err := os.ReadFile(filepath.Join(env.configHome, "artemis.jsonc"))
	if err != nil {
		t.Fatalf("read artemis.jsonc: %v", err)
	}
	var tree map[string]any
	if err := json.Unmarshal(rawConfig, &tree); err != nil {
		t.Fatalf("parse artemis.jsonc: %v", err)
	}
	if _, hasAgents := tree["agents"]; hasAgents {
		t.Errorf("artemis.jsonc still holds agents override after clearing pair: %s", rawConfig)
	}

	// File-agent create also validates the pair before writing any file.
	status, body = env.raw(t, http.MethodPost, wsPath+"/agents",
		`{"name":"paircheck","description":"Pair check","prompt":"Do things.","model":"local/lowonly","thoughtLevel":"high"}`)
	if status != http.StatusBadRequest || decodeErrorCode(t, body) != "model_variant_unavailable" {
		t.Fatalf("create file agent with bad pair = %d (%s), want 400 model_variant_unavailable", status, body)
	}
	if _, err := os.Stat(filepath.Join(env.configHome, "agents", "paircheck.md")); !os.IsNotExist(err) {
		t.Errorf("invalid pair still wrote an agent file (stat err = %v)", err)
	}
}

// TestSubagentModelPairPriority proves subagent pair resolution across three
// rounds: explicit tool model > profile settings pair > (inherit) parent's
// current pair, and subagent pins never overwrite the project's manual pair.
func TestSubagentModelPairPriority(t *testing.T) {
	t.Parallel()
	subCall := func(id, task, model string) fake.Step {
		payload := map[string]any{
			"agent": "general", "description": task, "prompt": task, "background": false,
		}
		if model != "" {
			payload["model"] = model
		}
		data, err := json.Marshal(payload)
		if err != nil {
			panic(err)
		}
		return fake.Step{
			ToolCalls: []provider.ToolCall{{ID: id, Name: "task", Input: string(data)}},
		}
	}
	env := startPairEnv(t,
		subCall("call_a", "child-task-A", ""),              // 0: round A tool call
		fake.Step{Deltas: []string{"child answer"}},        // 1: any child turn's final answer
		fake.Step{Deltas: []string{"parent final"}},        // 2: parent after subagent result
		subCall("call_b", "child-task-B", ""),              // 3: round B tool call
		subCall("call_c", "child-task-C", "local/lowonly"), // 4: round C tool call
	)
	isGeneralChild := func(r provider.Request) bool {
		if len(r.Tools) == 0 {
			return false
		}
		for _, tool := range r.Tools {
			if tool.Name == "task" {
				return false
			}
		}
		return true
	}
	env.models.Route = func(req provider.Request) int {
		// general and build share the same system prompt body; general denies
		// task so its request never advertises the task tool, distinguishing it
		// from the build parent turn.
		if isGeneralChild(req) {
			if !strings.HasPrefix(req.System, "You are Artemis, an interactive CLI tool") {
				t.Errorf("general child system prompt not aligned default prompt: %q", req.System[:min(len(req.System), 120)])
			}
			if strings.Contains(req.System, "You are a focused subagent.") {
				t.Errorf("general child system prompt still carries legacy subagent paragraph")
			}
			return 1
		}
		if len(req.Tools) == 0 || len(req.Messages) == 0 {
			return -1
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Role == provider.RoleTool {
			return 2
		}
		switch {
		case strings.Contains(last.Text, "round-A"):
			return 0
		case strings.Contains(last.Text, "round-B"):
			return 3
		case strings.Contains(last.Text, "round-C"):
			return 4
		}
		return -1
	}

	// Parent's own pair: alpha#low.
	parent := env.newSession(t, env.workspace(t))
	env.patchModel(t, parent.ID, "local/alpha#low")
	ws := parent.WorkspaceID

	// Round A: general has settings pair beta#high -> beats parent's alpha#low.
	status, body := env.raw(t, http.MethodPatch,
		"/api/v1/workspaces/"+string(ws)+"/agents/general", `{"model":"local/beta","thoughtLevel":"high"}`)
	if status != http.StatusOK {
		t.Fatalf("PATCH general override = %d (%s)", status, body)
	}
	env.runTurn(t, parent.ID, "round-A")

	// Round B: general model cleared to inherit -> parent pair alpha#low.
	status, body = env.raw(t, http.MethodPatch,
		"/api/v1/workspaces/"+string(ws)+"/agents/general", `{"model":""}`)
	if status != http.StatusOK {
		t.Fatalf("clear general model = %d (%s)", status, body)
	}
	var cleared struct {
		Model        string `json:"model"`
		ThoughtLevel string `json:"thoughtLevel"`
	}
	if err := json.Unmarshal(body, &cleared); err != nil {
		t.Fatalf("unmarshal cleared general: %v", err)
	}
	if cleared.Model != "" || cleared.ThoughtLevel != "" {
		t.Fatalf("clearing general model left pair = %+v", cleared)
	}
	env.runTurn(t, parent.ID, "round-B")

	// Round C: general has beta#high again, but tool explicitly passes lowonly.
	status, _ = env.raw(t, http.MethodPatch,
		"/api/v1/workspaces/"+string(ws)+"/agents/general", `{"model":"local/beta","thoughtLevel":"high"}`)
	if status != http.StatusOK {
		t.Fatalf("re-set general override status = %d", status)
	}
	env.runTurn(t, parent.ID, "round-C")

	// Every child turn request ran with the exact pair predicted by its rule.
	wantChildModels := map[string]string{
		"child-task-A": "local/beta#high",
		"child-task-B": "local/alpha#low",
		"child-task-C": "local/lowonly",
	}
	// Assert every spawned general child actually finished its turn; parent
	// success alone does not prove child model calls succeeded.
	{
		status, listBody := env.raw(t, http.MethodGet, "/api/v1/sessions?workspaceID="+url.QueryEscape(string(ws)), "")
		if status != http.StatusOK {
			t.Fatalf("ListSessions for child statuses = %d", status)
		}
		var childList protocol.SessionList
		if err := json.Unmarshal(listBody, &childList); err != nil {
			t.Fatalf("decode child session list: %v", err)
		}
		childrenSeen := 0
		for _, item := range childList.Items {
			if item.AgentID.Or("") != "general" || item.ParentID.Or("") != parent.ID {
				continue
			}
			childrenSeen++
			// Parent turn completion and a child's terminal execution row can
			// land a beat apart under Windows -race load; poll with the same
			// bounded budget instead of asserting on one instant snapshot.
			deadline := time.Now().Add(20 * time.Second)
			settled := false
			for {
				syncView, err := env.api.GetSessionSync(context.Background(), protocol.GetSessionSyncParams{ID: item.ID})
				if err != nil {
					t.Errorf("GetSessionSync child %s: %v", item.ID, err)
					break
				}
				if syncView.Execution.Set {
					st := syncView.Execution.Value.Status
					switch st {
					case protocol.ExecutionStatusSucceeded:
						settled = true
					case protocol.ExecutionStatusFailed, protocol.ExecutionStatusInterrupted:
						t.Errorf("child session %s execution finished unsuccessfully: %+v", item.ID, syncView.Execution.Value)
						settled = true
					}
					if !settled && time.Now().After(deadline) {
						t.Errorf("child session %s execution = %s, want succeeded", item.ID, st)
						break
					}
				} else if time.Now().After(deadline) {
					t.Errorf("child session %s has no execution after deadline, want succeeded", item.ID)
					break
				}
				if settled {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		if childrenSeen != 3 {
			t.Errorf("general child sessions = %d, want 3", childrenSeen)
		}
	}
	for task, wantModel := range wantChildModels {
		found := childRequestsFor(env, task)
		if len(found) == 0 {
			var summary []string
			for _, r := range env.models.Requests() {
				last := lastMessageText(r)
				if len(last) > 60 {
					last = last[:60]
				}
				summary = append(summary, fmt.Sprintf("{model:%s tools:%d last:%q sysPrefix:%q}", r.Model, len(r.Tools), last, r.System[:min(len(r.System), 30)]))
			}
			t.Errorf("no child provider request found for %s; all recorded requests (%d): %v", task, len(env.models.Requests()), summary)
			continue
		}
		for _, req := range found {
			if req.Model != wantModel || req.Options.ReasoningEffort != "" {
				t.Errorf("child %s request model = %q effort = %q, want %q with no effort overlay",
					task, req.Model, req.Options.ReasoningEffort, wantModel)
			}
		}
	}

	// Child session pins carry the same model pair as durable session.model.
	status, listBody := env.raw(t, http.MethodGet, "/api/v1/sessions?workspaceID="+url.QueryEscape(string(ws)), "")
	if status != http.StatusOK {
		t.Fatalf("ListSessions status = %d", status)
	}
	var list protocol.SessionList
	if err := json.Unmarshal(listBody, &list); err != nil {
		t.Fatalf("decode session list: %v", err)
	}
	childModels := map[string]bool{}
	for _, item := range list.Items {
		if item.AgentID.Or("") == "general" && item.ParentID.Or("") == parent.ID {
			childModels[item.Model.Or("")] = true
		}
	}
	for _, want := range []string{"local/beta#high", "local/alpha#low", "local/lowonly"} {
		if !childModels[want] {
			t.Errorf("child sessions missing pinned model %q (saw %v)", want, childModels)
		}
	}

	// Subagent pins never overwrote the project's manual pair (still parent's
	// explicit pick alpha#low).
	if got := env.workspaceModel(t, ws); got != "local/alpha#low" {
		t.Errorf("project remembered pair changed by subagent pins = %q, want local/alpha#low", got)
	}
}

func childRequestsFor(env *pairEnv, task string) []provider.Request {
	return env.primaryRequestsMatching(func(r provider.Request) bool {
		for _, tool := range r.Tools {
			if tool.Name == "task" {
				return false
			}
		}
		return strings.HasPrefix(r.System, "You are Artemis, an interactive CLI tool") && strings.Contains(lastMessageText(r), task)
	})
}
