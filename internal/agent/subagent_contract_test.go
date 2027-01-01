package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

type contractStream struct {
	events []provider.Event
	index  int
}

func (s *contractStream) Next(ctx context.Context) (provider.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.index >= len(s.events) {
		return &provider.Finish{Reason: "stop"}, nil
	}
	event := s.events[s.index]
	s.index++
	return event, nil
}

func (s *contractStream) Close() error { return nil }

type contractProvider struct {
	mu   sync.Mutex
	fn   func(context.Context, provider.Request) ([]provider.Event, error)
	seen []provider.Request
}

func (p *contractProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	p.seen = append(p.seen, req)
	p.mu.Unlock()
	events, err := p.fn(ctx, req)
	if err != nil {
		return nil, err
	}
	return &contractStream{events: events}, nil
}

func (p *contractProvider) requests() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]provider.Request(nil), p.seen...)
}

func contractTextEvents(text string) []provider.Event {
	return []provider.Event{&provider.TextDelta{Text: text}, &provider.Finish{Reason: "stop"}}
}

func contractToolEvents(calls ...provider.ToolCall) []provider.Event {
	return []provider.Event{&provider.ToolCalls{Calls: calls}, &provider.Finish{Reason: "tool_calls"}}
}

func contractLastUser(req provider.Request) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == provider.RoleUser {
			return req.Messages[i].Text
		}
	}
	return ""
}

func contractRoleCount(messages []provider.Message, role provider.Role) int {
	count := 0
	for _, message := range messages {
		if message.Role == role {
			count++
		}
	}
	return count
}

func contractToolNames(req provider.Request) map[string]string {
	out := map[string]string{}
	for _, definition := range req.Tools {
		out[definition.Name] = definition.Description
	}
	return out
}

func contractBuiltinProfiles(t *testing.T) map[string]definition.Agent {
	t.Helper()
	return definition.LoadAgents(definition.Options{}).Agents
}

// contractSystemPrompt mirrors the profile selection daemon wires into turns:
// session profile, its prompt/tools/rules, and child model precedence.
func contractSystemPrompt(store *state.Store, profiles map[string]definition.Agent) func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
	return func(ctx context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
		session, err := store.GetSession(ctx, turn.SessionID)
		if err != nil {
			return nil, err
		}
		profile, ok := profiles[session.AgentID]
		if !ok {
			profile = profiles["build"]
		}
		deny := append([]string(nil), profile.DenyTools...)
		evaluator := permission.NewEvaluator(permission.Config{Agent: profile.Rules})
		for action, names := range map[string][]string{
			permission.ActionRead:     {"read"},
			permission.ActionEdit:     {"write", "edit", "patch"},
			permission.ActionGlob:     {"glob"},
			permission.ActionGrep:     {"grep"},
			permission.ActionShell:    {"bash"},
			permission.ActionSubagent: {"task"},
			permission.ActionQuestion: {"question"},
			permission.ActionTodo:     {"todo"},
			permission.ActionSkill:    {"skill"},
		} {
			if evaluator.WhollyDenied(action) {
				deny = append(deny, names...)
			}
		}
		if evaluator.WhollyDenied(permission.ActionRead) {
			deny = append(deny, "glob", "grep")
		}
		model := profile.ModelReference()
		if model == "" {
			model = session.Model
		}
		if session.ModelOverride && session.Model != "" {
			model = session.Model
		}
		if model == "" {
			model = "p/parent"
		}
		return &agent.TurnContext{
			System:     profile.Prompt,
			Model:      model,
			AgentID:    profile.ID,
			Tools:      profile.Tools,
			DenyTools:  deny,
			AgentRules: profile.Rules,
		}, nil
	}
}

func startContractRuntime(t *testing.T, store *state.Store, model provider.Provider, profiles map[string]definition.Agent,
	tweak func(*agent.Options)) *agent.Runtime {
	t.Helper()
	return startRuntime(t, store, model, func(opts *agent.Options) {
		opts.SystemPrompt = contractSystemPrompt(store, profiles)
		opts.SubagentProfiles = func(context.Context, string, string) (map[string]definition.Agent, error) {
			return profiles, nil
		}
		opts.Model = "p/parent"
		if tweak != nil {
			tweak(opts)
		}
	})
}

// TestSubagentRunsSelectedGeneralAndExploreProfiles protects profile
// selection: each child runs its own profile prompt and tool filter (general
// shares build's default prompt and denies task; explore uses explore.txt and
// allows bash while denying write), and children receive no parent transcript.
func TestSubagentRunsSelectedGeneralAndExploreProfiles(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	profiles := contractBuiltinProfiles(t)
	if profiles["general"].Prompt != profiles["build"].Prompt {
		t.Fatal("general profile prompt must equal build aligned default prompt")
	}
	hasUserText := func(messages []provider.Message, want string) bool {
		for _, m := range messages {
			if m.Role == provider.RoleUser && strings.Contains(m.Text, want) {
				return true
			}
		}
		return false
	}
	model := &contractProvider{fn: func(_ context.Context, req provider.Request) ([]provider.Event, error) {
		switch {
		case strings.Contains(req.System, profiles["explore"].Prompt):
			if contractRoleCount(req.Messages, provider.RoleTool) == 0 {
				return contractToolEvents(
					provider.ToolCall{
						ID: "write_1", Name: "write",
						Input: `{"path":"explore-must-not-write.txt","content":"nope"}`,
					},
					provider.ToolCall{
						ID: "shell_1", Name: "bash",
						Input: `{"command":"echo explore-bash-ok"}`,
					},
				), nil
			}
			return contractTextEvents("explore answer"), nil
		case hasUserText(req.Messages, "general-only task"):
			return contractTextEvents("general answer"), nil
		default:
			if contractRoleCount(req.Messages, provider.RoleTool) >= 2 {
				return contractTextEvents("parent answer"), nil
			}
			return contractToolEvents(
				provider.ToolCall{ID: "sub_general", Name: "task",
					Input: `{"agent":"general","description":"general work","prompt":"general-only task"}`},
				provider.ToolCall{ID: "sub_explore", Name: "task",
					Input: `{"agent":"explore","description":"explore work","prompt":"explore-only task"}`},
			), nil
		}
	}}
	gate := permission.NewGate(permission.Options{})
	runtime := startContractRuntime(t, store, model, profiles, func(opts *agent.Options) {
		opts.Tools = tool.NewRuntime(tool.Options{Gate: gate})
	})
	promptSession(t, store, runtime, session, "parent-only prompt")

	if execution := waitTerminalExecution(t, store, session.ID); execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("parent execution = %+v, want succeeded", execution)
	}
	children := waitDescendants(t, store, session.ID, 2)
	byAgent := map[string]state.Session{}
	for _, id := range children {
		child, err := store.GetSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		byAgent[child.AgentID] = *child
	}
	if _, ok := byAgent["general"]; !ok {
		t.Fatalf("children by agent = %+v, want general", byAgent)
	}
	if _, ok := byAgent["explore"]; !ok {
		t.Fatalf("children by agent = %+v, want explore", byAgent)
	}
	if _, err := os.Stat(filepath.Join(session.Directory, "explore-must-not-write.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("explore child write tool modified workspace: %v", err)
	}

	exploreChecked, generalChecked := false, false
	for _, req := range model.requests() {
		tools := contractToolNames(req)
		switch {
		case strings.Contains(req.System, profiles["explore"].Prompt):
			exploreChecked = true
			for _, name := range []string{"write", "edit", "patch", "task"} {
				if _, ok := tools[name]; ok {
					t.Errorf("explore advertised denied tool %q", name)
				}
			}
			for _, name := range []string{"read", "glob", "grep", "bash"} {
				if _, ok := tools[name]; !ok {
					t.Errorf("explore did not advertise allowed tool %q", name)
				}
			}
			if contractRoleCount(req.Messages, provider.RoleTool) > 0 {
				var toolOut string
				for _, m := range req.Messages {
					if m.Role == provider.RoleTool {
						toolOut += m.Text + "\n"
					}
				}
				if !strings.Contains(toolOut, "explore-bash-ok") {
					t.Errorf("explore bash call did not execute and return output: %q", toolOut)
				}
				if !strings.Contains(toolOut, "Unknown tool: write") {
					t.Errorf("explore write call was not rejected as unknown tool: %q", toolOut)
				}
			}
		case hasUserText(req.Messages, "general-only task"):
			generalChecked = true
			if req.System != profiles["build"].Prompt {
				t.Errorf("general child system prompt = %q, want exact shared build default prompt", req.System[:min(len(req.System), 120)])
			}
			for _, name := range []string{"bash", "write", "read"} {
				if _, ok := tools[name]; !ok {
					t.Errorf("general did not advertise %q: %v", name, tools)
				}
			}
			if _, ok := tools["task"]; ok {
				t.Errorf("general advertised nested subagent: %v", tools)
			}
			for _, m := range req.Messages {
				if m.Role == provider.RoleUser && strings.Contains(m.Text, "parent-only prompt") {
					t.Errorf("general child saw parent transcript: %q", m.Text)
				}
			}
		}
	}
	if !exploreChecked || !generalChecked {
		t.Errorf("exploreChecked=%v generalChecked=%v, want both child profiles to have made a model request", exploreChecked, generalChecked)
	}
	parentTools := contractToolNames(model.requests()[0])
	description := parentTools["task"]
	if !strings.Contains(description, "Available subagents:") ||
		!strings.Contains(description, "- explore:") || !strings.Contains(description, "- general:") {
		t.Errorf("parent subagent description = %q, want available general and explore", description)
	}
}

// TestSubagentRejectsPrimaryUnknownHiddenAndDeniedAgents protects pre-create
// validation and the action=subagent resource naming the selected agent.
func TestSubagentRejectsPrimaryUnknownHiddenAndDeniedAgents(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	profiles := contractBuiltinProfiles(t)
	hidden := definition.Agent{
		ID: "hidden-worker", Description: "Hidden worker", Mode: definition.ModeSubagent,
		Hidden: true, Prompt: "HIDDEN WORKER",
	}
	profiles[hidden.ID] = hidden

	gate := permission.NewGate(permission.Options{Config: permission.Config{
		Global: []permission.Rule{{
			Action: permission.ActionSubagent, Resource: "explore", Effect: permission.Deny, Layer: permission.LayerGlobal,
		}},
	}})
	tools := tool.NewRuntime(tool.Options{Gate: gate})
	providerModel := &contractProvider{fn: func(context.Context, provider.Request) ([]provider.Event, error) {
		return contractTextEvents("general child answer"), nil
	}}
	runtime := startContractRuntime(t, store, providerModel, profiles, func(opts *agent.Options) {
		opts.Tools = tools
	})
	env := &tool.Env{
		SessionID: session.ID, WorkspaceID: session.WorkspaceID, AgentID: "build", Subagents: runtime,
	}

	cases := []struct {
		agent string
		code  string
	}{
		{"explore", "permission_denied"},
		{"build", "invalid_agent"},
		{"does-not-exist", "unknown_agent"},
		{"hidden-worker", "invalid_agent"},
	}
	for i, tc := range cases {
		_, failure := tools.Execute(ctx, env, tool.Call{
			ID: fmt.Sprintf("call_%d", i), Name: "task",
			Input: jsonRaw(map[string]any{"agent": tc.agent, "description": "task", "prompt": "do work"}),
		})
		if failure == nil || failure.Type != tc.code {
			t.Errorf("agent %q failure = %+v, want %s", tc.agent, failure, tc.code)
		}
	}
	if ids, err := store.DescendantSessionIDs(ctx, session.ID); err != nil || len(ids) != 0 {
		t.Fatalf("rejected spawns left child sessions: %v (%v)", ids, err)
	}

	result, failure := tools.Execute(ctx, env, tool.Call{
		ID: "call_allowed", Name: "task",
		Input: jsonRaw(map[string]any{"agent": "general", "description": "allowed", "prompt": "run"}),
	})
	if failure != nil {
		t.Fatalf("allowed general failed: %+v", failure)
	}
	if !strings.Contains(contentTextForContract(result), "general child answer") {
		t.Errorf("general result = %+v", result)
	}
	ids, err := store.DescendantSessionIDs(ctx, session.ID)
	if err != nil || len(ids) != 1 {
		t.Fatalf("children = %v (%v), want one", ids, err)
	}
	child, err := store.GetSession(ctx, ids[0])
	if err != nil || child.AgentID != "general" {
		t.Fatalf("child = %+v (%v), want general", child, err)
	}
}

func jsonRaw(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return raw
}

func contentTextForContract(result *tool.Result) string {
	if result == nil {
		return ""
	}
	var text strings.Builder
	for _, part := range result.Content {
		text.WriteString(part.Text)
	}
	return text.String()
}

// TestSubagentContinuationSwitchesAgentAndKeepsHistory protects sessionID
// continuation semantics and direct-child ownership checks.
func TestSubagentContinuationSwitchesAgentAndKeepsHistory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	profiles := contractBuiltinProfiles(t)
	model := &contractProvider{fn: func(_ context.Context, req provider.Request) ([]provider.Event, error) {
		return contractTextEvents("reply to " + contractLastUser(req)), nil
	}}
	runtime := startContractRuntime(t, store, model, profiles, nil)

	first, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "explore", Description: "initial title", Prompt: "first question",
	})
	if err != nil || first.State != tool.SubagentStateCompleted {
		t.Fatalf("first spawn = %+v (%v)", first, err)
	}
	continued, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "general", SessionID: first.SessionID,
		Description: "second label", Prompt: "second question",
	})
	if err != nil || continued.State != tool.SubagentStateCompleted || continued.SessionID != first.SessionID {
		t.Fatalf("continuation = %+v (%v), want same completed session", continued, err)
	}
	child, err := store.GetSession(ctx, first.SessionID)
	if err != nil || child.AgentID != "general" {
		t.Fatalf("continued child = %+v (%v), want general", child, err)
	}
	messages, err := store.ListMessages(ctx, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 4 || messages[0].Text != "first question" || messages[2].Text != "second question" ||
		messages[1].Text != "reply to first question" || messages[3].Text != "reply to second question" {
		t.Errorf("continued messages = %+v, want both turns retained", messages)
	}
	parentMessages, err := store.ListMessages(ctx, session.ID)
	if err != nil || len(parentMessages) != 0 {
		t.Errorf("parent messages = %+v (%v), child prompts must not be copied into parent", parentMessages, err)
	}

	otherRoot, err := store.CreateSession(ctx, session.WorkspaceID, "other root")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := store.CreateChildSession(ctx, otherRoot.ID, "foreign", "general")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sessionID string
		code      string
	}{{foreign.ID, "invalid_child_session"}, {"ses_missing", "subagent_not_found"}} {
		_, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
			ParentSessionID: session.ID, Agent: "general", SessionID: tc.sessionID,
			Description: "bad", Prompt: "should not run",
		})
		var toolErr *tool.Error
		if !errors.As(err, &toolErr) || toolErr.Type != tc.code {
			t.Errorf("sessionID %q error = %v, want %s", tc.sessionID, err, tc.code)
		}
	}
	foreignMessages, err := store.ListMessages(ctx, foreign.ID)
	if err != nil || len(foreignMessages) != 0 {
		t.Errorf("foreign child messages = %+v (%v), want untouched", foreignMessages, err)
	}
	if ids, err := store.DescendantSessionIDs(ctx, session.ID); err != nil || len(ids) != 1 {
		t.Errorf("descendants = %v (%v), want only the original child", ids, err)
	}
}

// TestSubagentModelRulesAndValidationBeforeCreation protects V2 model
// precedence and ensures invalid model/variant references leave no orphan row.
func TestSubagentModelRulesAndValidationBeforeCreation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	if _, err := store.SetSessionModel(ctx, session.ID, "p/parent"); err != nil {
		t.Fatal(err)
	}
	profiles := contractBuiltinProfiles(t)
	profiles["alpha"] = definition.Agent{
		ID: "alpha", Description: "Alpha", Mode: definition.ModeSubagent,
		Model: "p/alpha#fast", Prompt: "ALPHA PROFILE",
	}
	profiles["beta"] = definition.Agent{
		ID: "beta", Description: "Beta", Mode: definition.ModeSubagent,
		Model: "p/beta", Prompt: "BETA PROFILE",
	}
	profiles["nomodel"] = definition.Agent{
		ID: "nomodel", Description: "No model", Mode: definition.ModeSubagent, Prompt: "NOMODEL PROFILE",
	}
	profiles["broken"] = definition.Agent{
		ID: "broken", Description: "Broken model", Mode: definition.ModeSubagent,
		Model: "missing/agent-model", Prompt: "BROKEN PROFILE",
	}

	available := map[string][]string{
		"p/alpha":  {"fast", "slow"},
		"p/beta":   nil,
		"p/parent": nil,
		"p/extra":  {"max"},
	}
	validate := func(_ context.Context, _ string, raw string) (string, error) {
		ref, err := catalog.ParseReference(raw)
		if err != nil {
			return "", err
		}
		key := ref.ProviderID + "/" + ref.ModelID
		variants, ok := available[key]
		if !ok {
			return "", &catalog.Error{Code: catalog.CodeModelUnavailable, Message: key + " is not available"}
		}
		if !ref.IsDefault() {
			found := false
			for _, variant := range variants {
				if variant == ref.Variant {
					found = true
				}
			}
			if !found {
				return "", &catalog.Error{Code: catalog.CodeVariantUnavailable, Message: fmt.Sprintf("variant %q is unavailable", ref.Variant)}
			}
		}
		return ref.String(), nil
	}

	model := &contractProvider{fn: func(_ context.Context, req provider.Request) ([]provider.Event, error) {
		return contractTextEvents("ok@" + req.Model), nil
	}}
	runtime := startContractRuntime(t, store, model, profiles, func(opts *agent.Options) {
		opts.SubagentValidateModel = validate
	})

	alpha, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "alpha", Description: "alpha", Prompt: "one",
	})
	if err != nil {
		t.Fatalf("alpha spawn: %v", err)
	}
	assertChildModel := func(wantModel, wantAgent string) {
		t.Helper()
		child, err := store.GetSession(ctx, alpha.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if child.Model != wantModel || child.AgentID != wantAgent {
			t.Fatalf("child = model %q agent %q, want %q/%q", child.Model, child.AgentID, wantModel, wantAgent)
		}
	}
	assertChildModel("p/alpha#fast", "alpha")

	if _, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "alpha", SessionID: alpha.SessionID,
		Description: "explicit", Prompt: "two", Model: "p/extra#max",
	}); err != nil {
		t.Fatal(err)
	}
	assertChildModel("p/extra#max", "alpha")

	if _, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "alpha", SessionID: alpha.SessionID,
		Description: "same agent", Prompt: "three",
	}); err != nil {
		t.Fatal(err)
	}
	assertChildModel("p/extra#max", "alpha")

	if _, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "beta", SessionID: alpha.SessionID,
		Description: "switch beta", Prompt: "four",
	}); err != nil {
		t.Fatal(err)
	}
	assertChildModel("p/beta", "beta")

	if _, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "nomodel", SessionID: alpha.SessionID,
		Description: "switch nomodel", Prompt: "five",
	}); err != nil {
		t.Fatal(err)
	}
	assertChildModel("p/beta", "nomodel")

	childMessagesBefore, _ := store.ListMessages(ctx, alpha.SessionID)
	for _, bad := range []string{"p/alpha#missing", "missing/model", "not-a-model"} {
		_, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
			ParentSessionID: session.ID, Agent: "beta", SessionID: alpha.SessionID,
			Description: "invalid", Prompt: "must not run", Model: bad,
		})
		var toolErr *tool.Error
		if !errors.As(err, &toolErr) {
			t.Errorf("invalid model %q error = %v, want typed tool error", bad, err)
		}
	}
	assertChildModel("p/beta", "nomodel")
	if messages, _ := store.ListMessages(ctx, alpha.SessionID); len(messages) != len(childMessagesBefore) {
		t.Errorf("invalid models appended messages: before %d after %d", len(childMessagesBefore), len(messages))
	}

	for _, req := range []tool.SubagentRequest{
		{Agent: "beta", Model: "p/alpha#missing", Description: "bad variant", Prompt: "go"},
		{Agent: "broken", Description: "bad agent model", Prompt: "go"},
	} {
		req.ParentSessionID = session.ID
		if _, err := runtime.StartSubagent(ctx, req); err == nil {
			t.Errorf("new spawn %+v unexpectedly succeeded", req)
		}
	}
	children, err := store.DescendantSessionIDs(ctx, session.ID)
	if err != nil || len(children) != 1 || children[0] != alpha.SessionID {
		t.Fatalf("invalid spawns left orphan sessions: %v (%v)", children, err)
	}
}

// TestSubagentToolDescriptionFiltersByPermissionAndMatchesHook protects the
// dynamic available-subagent list and its consistency on context requests.
func TestSubagentToolDescriptionFiltersByPermissionAndMatchesHook(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	profiles := contractBuiltinProfiles(t)
	profiles["caller"] = definition.Agent{
		ID: "caller", Description: "Caller", Mode: definition.ModePrimary, Prompt: "CALLER PROFILE",
		Rules: []permission.Rule{{
			Action: permission.ActionSubagent, Resource: "secret-sub", Effect: permission.Deny, Layer: permission.LayerAgent,
		}},
	}
	profiles["custom-a"] = definition.Agent{ID: "custom-a", Description: "Alpha helper", Mode: definition.ModeSubagent, Prompt: "A"}
	profiles["custom-z"] = definition.Agent{ID: "custom-z", Description: "Zulu helper", Mode: definition.ModeSubagent, Prompt: "Z"}
	profiles["secret-sub"] = definition.Agent{ID: "secret-sub", Description: "Secret helper", Mode: definition.ModeSubagent, Prompt: "S"}
	if _, err := store.SetSessionAgent(context.Background(), session.ID, "caller"); err != nil {
		t.Fatal(err)
	}

	gate := permission.NewGate(permission.Options{Config: permission.Config{
		Global: []permission.Rule{{
			Action: permission.ActionSubagent, Resource: "custom-z", Effect: permission.Deny, Layer: permission.LayerGlobal,
		}},
	}})
	registry := hook.NewRegistry()
	hookDescriptions := make(chan string, 4)
	registry.OnSessionContext(func(event *hook.SessionContext) {
		if entry, ok := event.Tools["task"]; ok {
			hookDescriptions <- entry.Description
		}
	})

	model := &contractProvider{fn: func(context.Context, provider.Request) ([]provider.Event, error) {
		return contractTextEvents("done"), nil
	}}
	runtime := startContractRuntime(t, store, model, profiles, func(opts *agent.Options) {
		opts.Tools = tool.NewRuntime(tool.Options{Gate: gate})
		opts.SubagentDenied = func(_ string, agentID string, rules []permission.Rule) bool {
			return gate.Denied(permission.ActionSubagent, agentID, rules)
		}
		opts.Hooks = registry
	})
	promptSession(t, store, runtime, session, "list tools")
	if execution := waitTerminalExecution(t, store, session.ID); execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v", execution)
	}

	requests := model.requests()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	got := contractToolNames(requests[0])["task"]
	if got == "" {
		t.Fatal("subagent tool was not advertised")
	}
	if !strings.Contains(got, "- custom-a: Alpha helper") || !strings.Contains(got, "- general:") {
		t.Errorf("description = %q, want custom-a and general listed", got)
	}
	for _, forbidden := range []string{"custom-z", "secret-sub", "hidden-sub", "- build:", "- plan:", "compaction"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("description contains filtered %q: %q", forbidden, got)
		}
	}
	if strings.Index(got, "- custom-a:") > strings.Index(got, "- general:") {
		t.Errorf("available subagents are not sorted by ID: %q", got)
	}
	select {
	case fromHook := <-hookDescriptions:
		if fromHook != got {
			t.Errorf("context hook subagent description differs from provider request:\n%q\n%q", fromHook, got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("context hook did not observe subagent tool")
	}
}

// TestSubagentForegroundJoinsRunningChildWithoutSecondActor protects joining
// an already-running child: no duplicate actor, and the follow-up turn runs.
func TestSubagentForegroundJoinsRunningChildWithoutSecondActor(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	profiles := contractBuiltinProfiles(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	model := &contractProvider{fn: func(ctx context.Context, req provider.Request) ([]provider.Event, error) {
		switch contractLastUser(req) {
		case "first task":
			once.Do(func() { close(entered) })
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return contractTextEvents("first answer"), nil
		case "second task":
			return contractTextEvents("second answer"), nil
		default:
			return contractTextEvents("unexpected"), nil
		}
	}}
	runtime := startContractRuntime(t, store, model, profiles, nil)

	type result struct {
		outcome *tool.SubagentOutcome
		err     error
	}
	firstCh := make(chan result, 1)
	go func() {
		outcome, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
			ParentSessionID: session.ID, Agent: "general", Description: "first", Prompt: "first task",
		})
		firstCh <- result{outcome, err}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first child turn never entered provider")
	}
	childID := waitDescendants(t, store, session.ID, 1)[0]

	secondCh := make(chan result, 1)
	go func() {
		outcome, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
			ParentSessionID: session.ID, Agent: "general", SessionID: childID,
			Description: "second", Prompt: "second task",
		})
		secondCh <- result{outcome, err}
	}()
	select {
	case <-secondCh:
		t.Fatal("foreground continuation returned before the running child finished")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)

	for i, ch := range []<-chan result{firstCh, secondCh} {
		select {
		case got := <-ch:
			if got.err != nil || got.outcome.State != tool.SubagentStateCompleted || got.outcome.SessionID != childID {
				t.Fatalf("caller %d outcome = %+v (%v), want completed child", i, got.outcome, got.err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("caller %d did not finish after release", i)
		}
	}

	messages, err := store.ListMessages(ctx, childID)
	if err != nil {
		t.Fatal(err)
	}
	userTexts := []string{}
	for _, message := range messages {
		if message.Role == protocol.MessageRoleUser {
			userTexts = append(userTexts, message.Text)
		}
	}
	if strings.Join(userTexts, ",") != "first task,second task" {
		t.Errorf("child user messages = %v, want each prompt admitted exactly once", userTexts)
	}
	lastUserRequests := map[string]int{}
	for _, req := range model.requests() {
		lastUserRequests[contractLastUser(req)]++
	}
	if lastUserRequests["first task"] != 1 || lastUserRequests["second task"] != 1 {
		t.Errorf("provider requests by last user = %v, want one turn per task", lastUserRequests)
	}
}

// TestSubagentBackgroundContinuationReusesMarkerAndDeliversOnce protects
// background join, persisted selected agent/description, and one notification.
func TestSubagentBackgroundContinuationReusesMarkerAndDeliversOnce(t *testing.T) {
	ctx := context.Background()
	store, _, session := openStore(t)
	profiles := contractBuiltinProfiles(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	model := &contractProvider{fn: func(ctx context.Context, req provider.Request) ([]provider.Event, error) {
		switch contractLastUser(req) {
		case "bg first":
			once.Do(func() { close(entered) })
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return contractTextEvents("bg first answer"), nil
		case "bg second":
			return contractTextEvents("bg second answer"), nil
		default:
			return contractTextEvents("other answer"), nil
		}
	}}
	runtime := startContractRuntime(t, store, model, profiles, nil)

	first, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "explore", Description: "initial desc",
		Prompt: "bg first", Background: true,
	})
	if err != nil || first.State != tool.SubagentStateStarted {
		t.Fatalf("first background = %+v (%v)", first, err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("background child never started")
	}

	markers, err := store.ListBackgroundNotifications(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var notificationID string
	for _, marker := range markers {
		if marker.ChildID == first.SessionID {
			notificationID = marker.NotificationID
			if marker.Agent != "explore" || marker.Description != "initial desc" || marker.Status != state.BackgroundStatusRunning {
				t.Errorf("initial marker = %+v", marker)
			}
		}
	}
	if notificationID == "" {
		t.Fatal("no background marker persisted for running child")
	}

	// A foreground call joining a job that already owns background delivery
	// hands it back as running (V2 jobs.block on isBackgrounded).
	joined, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "explore", SessionID: first.SessionID,
		Description: "foreground observer", Prompt: "fg observer", Background: false,
	})
	if err != nil || joined.State != tool.SubagentStateStarted {
		t.Fatalf("foreground join of background child = %+v (%v), want running/started", joined, err)
	}

	second, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: session.ID, Agent: "general", SessionID: first.SessionID,
		Description: "second desc", Prompt: "bg second", Background: true,
	})
	if err != nil || second.State != tool.SubagentStateStarted || second.SessionID != first.SessionID {
		t.Fatalf("background continuation = %+v (%v)", second, err)
	}

	markers, err = store.ListBackgroundNotifications(ctx)
	if err != nil {
		t.Fatal(err)
	}
	childMarkers := 0
	for _, marker := range markers {
		if marker.ChildID == first.SessionID {
			childMarkers++
			if marker.NotificationID != notificationID || marker.Agent != "general" || marker.Description != "second desc" {
				t.Errorf("reused marker = %+v, want notification %s with general/second desc", marker, notificationID)
			}
		}
	}
	if childMarkers != 1 {
		t.Fatalf("running markers for child = %d, want 1", childMarkers)
	}
	close(release)

	deadline := time.Now().Add(15 * time.Second)
	found := false
	for time.Now().Before(deadline) {
		messages, err := store.ListMessages(ctx, session.ID)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, message := range messages {
			if strings.Contains(message.Text, `<subagent id="`+first.SessionID+`"`) {
				count++
				if strings.Contains(message.Text, "bg second answer") && strings.Contains(message.Text, `description="second desc"`) {
					found = true
				}
			}
		}
		if found {
			if count != 1 {
				t.Fatalf("subagent completion messages = %d, want 1", count)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !found {
		messages, _ := store.ListMessages(ctx, session.ID)
		t.Fatalf("timed out waiting for completion note; parent messages = %+v", messages)
	}
	child, err := store.GetSession(ctx, first.SessionID)
	if err != nil || child.AgentID != "general" {
		t.Errorf("child after background switch = %+v (%v), want general", child, err)
	}
}

// TestSubagentBackgroundMarkerAgentSurvivesRestart verifies the durable marker
// written by a selected agent's spawn keeps that agent and description across
// crash-style shutdown recovery and delivers its note once.
func TestSubagentBackgroundMarkerAgentSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store1, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := store1.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent, err := store1.CreateSession(ctx, ws.ID, "parent")
	if err != nil {
		t.Fatal(err)
	}
	profiles := contractBuiltinProfiles(t)

	entered := make(chan struct{})
	provider1 := &contractProvider{fn: func(ctx context.Context, req provider.Request) ([]provider.Event, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	opts1 := agent.Options{
		Provider: provider1,
		SubagentProfiles: func(context.Context, string, string) (map[string]definition.Agent, error) {
			return profiles, nil
		},
		SystemPrompt: contractSystemPrompt(store1, profiles),
	}
	runtime1 := agent.New(store1, opts1)
	runtime1.Start(ctx)
	outcome, err := runtime1.StartSubagent(ctx, tool.SubagentRequest{
		ParentSessionID: parent.ID, Agent: "explore", Description: "restart desc",
		Prompt: "durable explore work", Background: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first runtime child never entered provider")
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(ctx, 5*time.Second)
	defer shutdownCancel()
	if err := runtime1.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
	markers, err := store1.ListBackgroundNotifications(ctx)
	if err != nil || len(markers) != 1 {
		t.Fatalf("markers after shutdown = %+v (%v), want 1 running marker", markers, err)
	}
	if markers[0].Agent != "explore" || markers[0].Description != "restart desc" ||
		markers[0].Status != state.BackgroundStatusRunning {
		t.Errorf("persisted marker = %+v, want selected agent explore and restart desc", markers[0])
	}
	if err := store1.Close(); err != nil {
		t.Fatal(err)
	}

	store2 := reopenAgentStore(t, dir)
	defer func() { _ = store2.Close() }()
	if _, err := agent.Recover(ctx, store2, discardAgentLogger()); err != nil {
		t.Fatal(err)
	}
	// Child and parent share provider2: give each a distinct response so the
	// parent's reaction to the completion note is never mistaken for a second
	// child notification.
	provider2 := &contractProvider{fn: func(_ context.Context, req provider.Request) ([]provider.Event, error) {
		if strings.Contains(req.System, profiles["explore"].Prompt) {
			return contractTextEvents("recovered explore answer"), nil
		}
		return contractTextEvents("parent reacted to subagent note"), nil
	}}
	runtime2 := agent.New(store2, agent.Options{
		Provider:     provider2,
		Logger:       discardAgentLogger(),
		SystemPrompt: contractSystemPrompt(store2, profiles),
	})
	runtime2.Start(ctx)
	defer func() { _ = runtime2.Shutdown(context.Background()) }()
	if err := runtime2.ResumeSuspended(ctx); err != nil {
		t.Fatal(err)
	}

	// Wait until the child finished on restart AND the parent consumed its
	// completion note in a turn (proving the parent was woken once and ran).
	waitForMessagesContaining(t, store2, parent.ID, "parent reacted to subagent note", 1)
	childReplies := waitForMessagesContaining(t, store2, outcome.SessionID, "recovered explore answer", 1)

	// Strong once-only assertions over the settled post-turn projection:
	// exactly one child assistant answer, exactly one user-role <subagent>
	// completion note to the right parent with the right agent's description,
	// and no leftover marker to deliver on another boot.
	parentMessages, err := store2.ListMessages(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	var notes []state.Message
	for _, m := range parentMessages {
		if m.Role == protocol.MessageRoleUser && strings.Contains(m.Text, "<subagent ") {
			notes = append(notes, m)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0].Text, `description="restart desc"`) ||
		!strings.Contains(notes[0].Text, `state="completed"`) ||
		!strings.Contains(notes[0].Text, outcome.SessionID) ||
		!strings.Contains(notes[0].Text, "recovered explore answer") {
		t.Fatalf("recovered subagent notes = %+v, want one user note with child ID, completed state, restart desc and child answer", notes)
	}
	if len(childReplies) != 1 {
		t.Fatalf("recovered child answers = %+v, want child executed once", childReplies)
	}
	if markers, err := store2.ListBackgroundNotifications(ctx); err != nil || len(markers) != 0 {
		t.Fatalf("markers after recovered delivery = %+v (%v), want all admitted and cleared", markers, err)
	}
	child, err := store2.GetSession(ctx, outcome.SessionID)
	if err != nil || child.AgentID != "explore" {
		t.Fatalf("recovered child = %+v (%v), want explore", child, err)
	}
	childExec, err := store2.LatestExecution(ctx, outcome.SessionID)
	if err != nil || childExec.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("recovered child execution = %+v (%v), want succeeded", childExec, err)
	}
}
