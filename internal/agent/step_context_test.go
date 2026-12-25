package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/skill"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// stepCtxReply scripts one provider stream's events and trailing error.
type stepCtxReply struct {
	events []provider.Event
	err    error
}

// stepCtxProvider answers Stream calls in order from a callback and records
// every outgoing request.
type stepCtxProvider struct {
	mu    sync.Mutex
	calls int
	reqs  []provider.Request
	reply func(call int, req provider.Request) stepCtxReply
}

func (p *stepCtxProvider) Stream(_ context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.reqs = append(p.reqs, req)
	replyFn := p.reply
	p.mu.Unlock()
	return &stepCtxStream{reply: replyFn(call, req)}, nil
}

func (p *stepCtxProvider) requests() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]provider.Request(nil), p.reqs...)
}

type stepCtxStream struct {
	reply stepCtxReply
	index int
}

func (s *stepCtxStream) Next(ctx context.Context) (provider.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.index < len(s.reply.events) {
		event := s.reply.events[s.index]
		s.index++
		return event, nil
	}
	if s.reply.err != nil {
		return nil, s.reply.err
	}
	return nil, io.EOF
}

func (s *stepCtxStream) Close() error { return nil }

func stepCtxTextEvents(text string) []provider.Event {
	return []provider.Event{&provider.TextDelta{Text: text}, &provider.Finish{Reason: "stop"}}
}

func stepCtxToolEvents(calls ...provider.ToolCall) []provider.Event {
	return []provider.Event{&provider.ToolCalls{Calls: calls}, &provider.Finish{Reason: "stop"}}
}

// stepCtxDynamic supplies a mutable set of workspace-scoped tools, standing in
// for an MCP client's live tool catalog.
type stepCtxDynamic struct {
	mu    sync.Mutex
	tools []tool.Tool
}

func (d *stepCtxDynamic) Tools(string) []tool.Tool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]tool.Tool(nil), d.tools...)
}

func (d *stepCtxDynamic) set(tools ...tool.Tool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tools = tools
}

// stepCtxMCPTool is a minimal dynamic tool that runs without permission checks.
type stepCtxMCPTool struct {
	name string
}

func (m stepCtxMCPTool) Name() string                 { return m.name }
func (m stepCtxMCPTool) Description() string          { return "dynamic " + m.name }
func (m stepCtxMCPTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (m stepCtxMCPTool) Prepare(json.RawMessage, *tool.Env) (*tool.Plan, error) {
	return &tool.Plan{
		Run: func(context.Context) (*tool.Result, error) {
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: m.name + " ok"}}}, nil
		},
	}, nil
}

// stepCtxGate records the agent rules each authorized tool request carried.
type stepCtxGate struct {
	mu       sync.Mutex
	requests []permission.Request
}

func (g *stepCtxGate) Authorize(_ context.Context, req permission.Request) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = append(g.requests, req)
	return nil
}

func (g *stepCtxGate) seen() []permission.Request {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]permission.Request(nil), g.requests...)
}

// stepCtxHookCall records the model, agent, and kind one hook event carried.
type stepCtxHookCall struct {
	kind       hook.SessionRequestKind
	agent      string
	providerID string
	modelID    string
	variant    string
}

func toolDefinitionNamed(req provider.Request, name string) (provider.ToolDefinition, bool) {
	for _, def := range req.Tools {
		if def.Name == name {
			return def, true
		}
	}
	return provider.ToolDefinition{}, false
}

func hasToolDefinition(req provider.Request, name string) bool {
	_, ok := toolDefinitionNamed(req, name)
	return ok
}

func toolNamesOf(req provider.Request) []string {
	out := make([]string, 0, len(req.Tools))
	for _, def := range req.Tools {
		out = append(out, def.Name)
	}
	return out
}

func hasRuleResource(rules []permission.Rule, resource string) bool {
	for _, rule := range rules {
		if rule.Resource == resource {
			return true
		}
	}
	return false
}

// TestStepBoundaryRefreshesSelectionToolsRulesAndSubagents protects V2's
// per-step context reload: Step 2 re-resolves system prefix, model/variant,
// reasoning effort, limits, skills, tool profile, agent rules, dynamic MCP
// tools, and the Available subagents suffix, and the step's provider request,
// hooks, and tool executions all use that one Step 2 selection. Reasoning
// metadata stays tagged with its exact origin provider and model.
func TestStepBoundaryRefreshesSelectionToolsRulesAndSubagents(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	skillsA := &skillToolStore{manager: skill.New(store, []definition.Skill{{
		ID: "alpha", Name: "Alpha", Body: "alpha body", BaseDir: "/skills/alpha",
	}})}
	skillsB := &skillToolStore{manager: skill.New(store, []definition.Skill{{
		ID: "beta", Name: "Beta", Body: "beta body", BaseDir: "/skills/beta",
	}})}

	dyn := &stepCtxDynamic{}
	dyn.set(stepCtxMCPTool{name: "mcp_one"})
	gate := &stepCtxGate{}
	providerImpl := &stepCtxProvider{reply: func(call int, _ provider.Request) stepCtxReply {
		switch call {
		case 1:
			return stepCtxReply{events: append([]provider.Event{
				&provider.ReasoningDelta{
					Text: "thinking as model-a",
					Meta: &provider.ProviderMeta{
						ProviderID: "p1", ModelID: "model-a", Protocol: provider.ProtocolAnthropicMessages,
						Signature: "sig-a",
					},
				},
			}, stepCtxToolEvents(provider.ToolCall{ID: "call_skill_a", Name: "skill", Input: `{"name":"alpha"}`})...)}
		case 2:
			return stepCtxReply{events: stepCtxToolEvents(
				provider.ToolCall{ID: "call_skill_b", Name: "skill", Input: `{"name":"beta"}`},
				provider.ToolCall{ID: "call_shell", Name: "shell", Input: `{"command":"echo hi"}`},
			)}
		default:
			return stepCtxReply{events: stepCtxTextEvents("done")}
		}
	}}

	var mu sync.Mutex
	profiles := map[string]definition.Agent{
		"sub-a": {ID: "sub-a", Mode: definition.ModeSubagent, Description: "Alpha v1"},
		"sub-b": {ID: "sub-b", Mode: definition.ModeSubagent, Description: "Beta v1"},
	}
	rulesA := []permission.Rule{{Action: permission.ActionSkill, Resource: "alpha", Effect: permission.Allow, Layer: permission.LayerAgent}}
	rulesB := []permission.Rule{
		{Action: permission.ActionSkill, Resource: "beta", Effect: permission.Allow, Layer: permission.LayerAgent},
		{Action: permission.ActionSubagent, Resource: "sub-b", Effect: permission.Deny, Layer: permission.LayerAgent},
	}
	resolveCalls := 0
	var turnRequests []agent.TurnRequest

	registry := hook.NewRegistry()
	var hookMu sync.Mutex
	var hookCalls []stepCtxHookCall
	registry.OnSessionContext(func(event *hook.SessionContext) {
		hookMu.Lock()
		defer hookMu.Unlock()
		hookCalls = append(hookCalls, stepCtxHookCall{
			kind:       hook.RequestKindPrimary,
			agent:      event.Agent,
			providerID: event.Model.ProviderID,
			modelID:    event.Model.ID,
			variant:    event.Model.Variant,
		})
	})
	registry.OnSessionModelRequest(func(event *hook.SessionModelRequest) {
		hookMu.Lock()
		defer hookMu.Unlock()
		hookCalls = append(hookCalls, stepCtxHookCall{
			kind:       event.Kind,
			agent:      event.Agent,
			providerID: event.Model.ProviderID,
			modelID:    event.Model.ID,
			variant:    event.Model.Variant,
		})
	})

	tools := tool.NewRuntime(tool.Options{Gate: gate, Dynamic: dyn})
	runtime := agent.New(store, agent.Options{
		Provider:   providerImpl,
		Tools:      tools,
		Hooks:      registry,
		RetryDelay: func(int) time.Duration { return time.Millisecond },
		MaxRetries: 2,
		SubagentProfiles: func(context.Context, string) (map[string]definition.Agent, error) {
			mu.Lock()
			defer mu.Unlock()
			out := make(map[string]definition.Agent, len(profiles))
			for id, profile := range profiles {
				out[id] = profile
			}
			return out, nil
		},
		SystemPrompt: func(_ context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
			mu.Lock()
			defer mu.Unlock()
			resolveCalls++
			turnRequests = append(turnRequests, turn)
			if resolveCalls == 1 {
				return &agent.TurnContext{
					System: "STEP ONE SYSTEM", Model: "p1/model-a#low", AgentID: "agent-one",
					ContextWindow: 100_000, OutputLimit: 2_000,
					Skills: skillsA, AgentRules: rulesA,
				}, nil
			}
			dyn.set(stepCtxMCPTool{name: "mcp_two"})
			profiles["sub-a"] = definition.Agent{ID: "sub-a", Mode: definition.ModeSubagent, Description: "Alpha v2"}
			profiles["sub-b"] = definition.Agent{ID: "sub-b", Mode: definition.ModeSubagent, Description: "Beta v2"}
			return &agent.TurnContext{
				System: "STEP TWO SYSTEM", Model: "p2/model-b#high", AgentID: "agent-two",
				ContextWindow: 120_000, OutputLimit: 4_000,
				Skills: skillsB, DenyTools: []string{"shell"}, AgentRules: rulesB,
			}, nil
		},
		Logger: discardAgentLogger(),
	})
	runtime.Start(context.Background())
	defer func() { _ = runtime.Shutdown(context.Background()) }()

	promptSession(t, store, runtime, session, "run two steps")
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}

	mu.Lock()
	gotResolve := resolveCalls
	gotTurnRequests := append([]agent.TurnRequest(nil), turnRequests...)
	mu.Unlock()
	if gotResolve != 3 {
		t.Fatalf("SystemPrompt resolved %d times, want once per step (3 steps)", gotResolve)
	}
	for i, turn := range gotTurnRequests {
		if turn.ItemID != gotTurnRequests[0].ItemID || turn.SessionID != session.ID || turn.WorkspaceID != session.WorkspaceID {
			t.Errorf("step %d TurnRequest = %+v, want the same turn item request as step 0", i, turn)
		}
	}

	reqs := providerImpl.requests()
	if len(reqs) != 3 {
		t.Fatalf("provider requests = %d, want 3", len(reqs))
	}
	// Reasoning effort is carried by the model reference's #variant and left to
	// the provider registry's variant overlay, never an independent override.
	if reqs[0].Model != "p1/model-a#low" || reqs[0].System != "STEP ONE SYSTEM" ||
		reqs[0].Options.ReasoningEffort != "" || reqs[0].MaxOutputTokens != 2_000 {
		t.Errorf("step 1 request = model %q system %q effort %q maxOut %d, want step 1 selection",
			reqs[0].Model, reqs[0].System, reqs[0].Options.ReasoningEffort, reqs[0].MaxOutputTokens)
	}
	for i := 1; i < 3; i++ {
		if reqs[i].Model != "p2/model-b#high" || reqs[i].System != "STEP TWO SYSTEM" ||
			reqs[i].Options.ReasoningEffort != "" || reqs[i].MaxOutputTokens != 4_000 {
			t.Errorf("request %d = model %q system %q effort %q maxOut %d, want step 2 selection",
				i, reqs[i].Model, reqs[i].System, reqs[i].Options.ReasoningEffort, reqs[i].MaxOutputTokens)
		}
	}

	if !hasToolDefinition(reqs[0], "shell") || !hasToolDefinition(reqs[0], "mcp_one") || hasToolDefinition(reqs[0], "mcp_two") {
		t.Errorf("step 1 tools = %v, want shell and mcp_one present and mcp_two absent", toolNamesOf(reqs[0]))
	}
	if hasToolDefinition(reqs[1], "shell") || hasToolDefinition(reqs[1], "mcp_one") || !hasToolDefinition(reqs[1], "mcp_two") {
		t.Errorf("step 2 tools = %v, want shell and mcp_one omitted and mcp_two advertised", toolNamesOf(reqs[1]))
	}
	subDef0, ok0 := toolDefinitionNamed(reqs[0], "subagent")
	subDef1, ok1 := toolDefinitionNamed(reqs[1], "subagent")
	if !ok0 || !ok1 {
		t.Fatalf("subagent definition missing: step1=%v step2=%v", ok0, ok1)
	}
	if !strings.Contains(subDef0.Description, "sub-a: Alpha v1") || !strings.Contains(subDef0.Description, "sub-b: Beta v1") {
		t.Errorf("step 1 subagent description = %q, want initial Available subagents", subDef0.Description)
	}
	if !strings.Contains(subDef1.Description, "sub-a: Alpha v2") || strings.Contains(subDef1.Description, "sub-b:") {
		t.Errorf("step 2 subagent description = %q, want updated descriptions minus rules-denied sub-b", subDef1.Description)
	}

	activeSkills, err := store.ListSessionSkills(context.Background(), session.ID)
	if err != nil || len(activeSkills) != 2 {
		t.Fatalf("active skills = %+v, %v; want alpha and beta activated under step skills", activeSkills, err)
	}
	if failure := toolFailure(t, store, session.ID, "shell"); failure.Error.Type != "unknown_tool" {
		t.Errorf("step 2 shell failure = %+v, want unknown_tool from refreshed profile", failure.Error)
	}
	gateReqs := gate.seen()
	if len(gateReqs) != 2 {
		t.Fatalf("gate requests = %d, want 2 skill checks (shell never reached the gate)", len(gateReqs))
	}
	if len(gateReqs[0].AgentRules) != 1 || gateReqs[0].AgentRules[0].Resource != "alpha" ||
		!hasRuleResource(gateReqs[1].AgentRules, "beta") {
		t.Errorf("gate AgentRules = %+v / %+v, want step 1 rulesA then step 2 rulesB",
			gateReqs[0].AgentRules, gateReqs[1].AgentRules)
	}

	foundOrigin := false
	for _, msg := range reqs[1].Messages {
		for _, part := range msg.Reasoning {
			if part.Meta != nil && part.Meta.Signature == "sig-a" &&
				part.Meta.Matches("p1", "model-a") && !part.Meta.Matches("p2", "model-b") {
				foundOrigin = true
			}
		}
	}
	if !foundOrigin {
		t.Errorf("step 2 messages lost exact reasoning meta after model switch: %+v", reqs[1].Messages)
	}

	hookMu.Lock()
	gotHooks := append([]stepCtxHookCall(nil), hookCalls...)
	hookMu.Unlock()
	var primaryHooks []stepCtxHookCall
	for _, call := range gotHooks {
		if call.kind == hook.RequestKindPrimary {
			primaryHooks = append(primaryHooks, call)
		}
	}
	if len(primaryHooks) != 6 {
		t.Fatalf("primary hook calls = %d, want 3 context + 3 model.request", len(primaryHooks))
	}
	for _, call := range primaryHooks[:2] {
		if call.agent != "agent-one" || call.providerID != "p1" || call.modelID != "model-a" || call.variant != "low" {
			t.Errorf("step 1 hook call = %+v, want step 1 model/agent", call)
		}
	}
	for _, call := range primaryHooks[2:] {
		if call.agent != "agent-two" || call.providerID != "p2" || call.modelID != "model-b" || call.variant != "high" {
			t.Errorf("later hook call = %+v, want step 2 model/agent", call)
		}
	}
}

// TestStepAutoCompactionUsesStepSelection proves the automatic ceiling and
// compaction summary of Step 2 run with Step 2's freshly resolved context
// window, model, and agent profile rather than Step 1's.
func TestStepAutoCompactionUsesStepSelection(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	longAnswer := strings.Repeat("context ", 5_000)
	seedCompactionTurn(t, store, session.ID, "first question", longAnswer)

	summary := summaryWithHeadings("Step two summary.")
	providerImpl := &stepCtxProvider{reply: func(call int, _ provider.Request) stepCtxReply {
		switch call {
		case 1:
			return stepCtxReply{events: stepCtxToolEvents(provider.ToolCall{ID: "c1", Name: "no_such_tool", Input: `{}`})}
		case 2:
			return stepCtxReply{events: stepCtxTextEvents(summary)}
		default:
			return stepCtxReply{events: stepCtxTextEvents("after compact")}
		}
	}}

	var hookMu sync.Mutex
	var compactionHooks []stepCtxHookCall
	registry := hook.NewRegistry()
	registry.OnSessionModelRequest(func(event *hook.SessionModelRequest) {
		hookMu.Lock()
		defer hookMu.Unlock()
		compactionHooks = append(compactionHooks, stepCtxHookCall{
			kind:       event.Kind,
			agent:      event.Agent,
			providerID: event.Model.ProviderID,
			modelID:    event.Model.ID,
		})
	})

	var mu sync.Mutex
	resolveCalls := 0
	runtime := agent.New(store, agent.Options{
		Provider:                providerImpl,
		Hooks:                   registry,
		CompactionReserveTokens: 500,
		CompactionKeepTokens:    100,
		Logger:                  discardAgentLogger(),
		SystemPrompt: func(_ context.Context, _ agent.TurnRequest) (*agent.TurnContext, error) {
			mu.Lock()
			defer mu.Unlock()
			resolveCalls++
			if resolveCalls == 1 {
				return &agent.TurnContext{System: "FIRST", Model: "p1/model-a", AgentID: "agent-one", ContextWindow: 50_000}, nil
			}
			return &agent.TurnContext{System: "SECOND", Model: "p2/model-b", AgentID: "agent-two", ContextWindow: 5_000}, nil
		},
	})
	runtime.Start(context.Background())
	defer func() { _ = runtime.Shutdown(context.Background()) }()

	promptSession(t, store, runtime, session, "new question")
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}

	reqs := providerImpl.requests()
	if len(reqs) != 3 {
		t.Fatalf("provider requests = %d, want step 1 main, summary, step 2 main", len(reqs))
	}
	if reqs[0].Model != "p1/model-a" || reqs[0].System != "FIRST" {
		t.Errorf("step 1 main request = %q / %q, want step 1 model and system", reqs[0].Model, reqs[0].System)
	}
	if reqs[1].Model != "p2/model-b" {
		t.Errorf("summary request model = %q, want step 2 model p2/model-b", reqs[1].Model)
	}
	if reqs[2].Model != "p2/model-b" || reqs[2].System != "SECOND" {
		t.Errorf("step 2 main request = %q / %q, want step 2 model and system", reqs[2].Model, reqs[2].System)
	}
	foundSummary := false
	for _, msg := range reqs[2].Messages {
		if strings.Contains(msg.Text, "Step two summary.") {
			foundSummary = true
		}
	}
	if !foundSummary {
		t.Errorf("step 2 main request did not use compacted conversation: %+v", reqs[2].Messages)
	}

	hookMu.Lock()
	defer hookMu.Unlock()
	foundCompactHook := false
	for _, call := range compactionHooks {
		if call.kind == hook.RequestKindCompaction {
			foundCompactHook = true
			if call.providerID+"/"+call.modelID != "p2/model-b" || call.agent != "agent-two" {
				t.Errorf("compaction model.request hook = %+v, want step 2 model and agent", call)
			}
		}
	}
	if !foundCompactHook {
		t.Error("compaction summary ran without session.model.request hook event")
	}
}

// TestSameStepRetryKeepsStepSelectionAndSingleInboxDelivery protects retry
// semantics: a failed attempt inside a Step retries with that Step's already
// resolved selection and never re-delivers the inbox item or forces a context
// refresh per attempt.
func TestSameStepRetryKeepsStepSelectionAndSingleInboxDelivery(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	dyn := &stepCtxDynamic{}
	dyn.set(stepCtxMCPTool{name: "probe"})
	providerImpl := &stepCtxProvider{reply: func(call int, _ provider.Request) stepCtxReply {
		switch call {
		case 1:
			return stepCtxReply{err: &provider.Error{
				Code: provider.CodeRateLimited, Message: "try again", Retryable: true,
			}}
		case 2:
			return stepCtxReply{events: stepCtxToolEvents(provider.ToolCall{ID: "p1", Name: "probe", Input: `{}`})}
		default:
			return stepCtxReply{events: stepCtxTextEvents("done")}
		}
	}}

	var mu sync.Mutex
	resolveCalls := 0
	runtime := agent.New(store, agent.Options{
		Provider:   providerImpl,
		Tools:      tool.NewRuntime(tool.Options{Gate: allowAll{}, Dynamic: dyn}),
		MaxRetries: 3,
		RetryDelay: func(int) time.Duration { return time.Millisecond },
		Logger:     discardAgentLogger(),
		SystemPrompt: func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			mu.Lock()
			defer mu.Unlock()
			resolveCalls++
			n := resolveCalls
			return &agent.TurnContext{
				System: fmt.Sprintf("STEP-SYS-%d", n), Model: fmt.Sprintf("p/model-%d", n),
				OutputLimit: int64((n + 1) * 1_000),
			}, nil
		},
	})
	runtime.Start(context.Background())
	defer func() { _ = runtime.Shutdown(context.Background()) }()

	promptSession(t, store, runtime, session, "retry inside step")
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}

	mu.Lock()
	gotResolve := resolveCalls
	mu.Unlock()
	if gotResolve != 2 {
		t.Errorf("SystemPrompt resolved %d times, want 2 (once per step, not per retry attempt)", gotResolve)
	}
	reqs := providerImpl.requests()
	if len(reqs) != 3 {
		t.Fatalf("provider requests = %d, want 2 attempts in step 1 plus 1 in step 2", len(reqs))
	}
	for i := 0; i < 2; i++ {
		if reqs[i].System != "STEP-SYS-1" || reqs[i].Model != "p/model-1" || reqs[i].MaxOutputTokens != 2_000 {
			t.Errorf("step 1 attempt %d = %q / %q / %d, want pinned step 1 selection",
				i+1, reqs[i].System, reqs[i].Model, reqs[i].MaxOutputTokens)
		}
	}
	if reqs[2].System != "STEP-SYS-2" || reqs[2].Model != "p/model-2" || reqs[2].MaxOutputTokens != 3_000 {
		t.Errorf("step 2 request = %q / %q / %d, want refreshed step 2 selection",
			reqs[2].System, reqs[2].Model, reqs[2].MaxOutputTokens)
	}

	events := readAllSessionEvents(t, store, session.ID)
	if got := countEventType(events, protocol.EventInboxDelivered); got != 1 {
		t.Errorf("inbox.delivered count = %d, want 1 despite retry and multi-step", got)
	}
	if got := countEventType(events, protocol.EventInboxConsumed); got != 1 {
		t.Errorf("inbox.consumed count = %d, want 1", got)
	}
	if got := countEventType(events, protocol.EventExecutionSucceeded); got != 1 {
		t.Errorf("execution.succeeded count = %d, want 1", got)
	}
	items, err := store.ListInbox(context.Background(), session.ID)
	if err != nil || len(items) != 0 {
		t.Errorf("open inbox items = %+v, %v; want empty", items, err)
	}
}

// TestStepContextResolutionFailureClosesOnceWithoutOpeningStep protects step
// boundary failure cleanup: a context that fails to resolve never opens a
// step, never starts a snapshot or message, and closes the execution once
// through the existing turnFailure or interrupt rules.
func TestStepContextResolutionFailureClosesOnceWithoutOpeningStep(t *testing.T) {
	t.Parallel()

	t.Run("turn failure consumes once and releases claim", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		providerImpl := &stepCtxProvider{reply: func(call int, _ provider.Request) stepCtxReply {
			if call == 1 {
				return stepCtxReply{events: stepCtxToolEvents(provider.ToolCall{ID: "c1", Name: "no_such_tool", Input: `{}`})}
			}
			return stepCtxReply{events: stepCtxTextEvents("unreachable")}
		}}
		resolveCalls := 0
		runtime := agent.New(store, agent.Options{
			Provider: providerImpl,
			Tools:    tool.NewRuntime(tool.Options{Gate: allowAll{}}),
			Logger:   discardAgentLogger(),
			SystemPrompt: func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
				resolveCalls++
				if resolveCalls == 2 {
					return nil, errors.New("config backend unavailable")
				}
				return &agent.TurnContext{System: "S1", Model: "p/m1"}, nil
			},
		})
		runtime.Start(context.Background())
		defer func() { _ = runtime.Shutdown(context.Background()) }()

		promptSession(t, store, runtime, session, "fail at step 2")
		execution := waitTerminalExecution(t, store, session.ID)
		if execution.Status != protocol.ExecutionStatusFailed || execution.Code != "internal_error" {
			t.Fatalf("execution = %+v, want failed/internal_error", execution)
		}
		waitClaimReleased(t, store, session.ID)

		events := readAllSessionEvents(t, store, session.ID)
		for typ, want := range map[string]int{
			protocol.EventStepStarted:          1,
			protocol.EventStepEnded:            1,
			protocol.EventMessageStarted:       1,
			protocol.EventInboxDelivered:       1,
			protocol.EventInboxConsumed:        1,
			protocol.EventInboxReset:           0,
			protocol.EventExecutionFailed:      1,
			protocol.EventExecutionInterrupted: 0,
			protocol.EventExecutionSucceeded:   0,
		} {
			if got := countEventType(events, typ); got != want {
				t.Errorf("%s count = %d, want %d", typ, got, want)
			}
		}
		if open, err := store.OpenToolCalls(context.Background(), session.ID); err != nil || len(open) != 0 {
			t.Errorf("open tool calls = %+v, %v; want none", open, err)
		}
		if len(providerImpl.requests()) != 1 {
			t.Errorf("provider requests = %d, want only step 1 ran", len(providerImpl.requests()))
		}
	})

	t.Run("interrupt resets inbox once without consuming or duplicate terminal", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		providerImpl := &stepCtxProvider{reply: func(call int, _ provider.Request) stepCtxReply {
			if call == 1 {
				return stepCtxReply{events: stepCtxToolEvents(provider.ToolCall{ID: "c1", Name: "no_such_tool", Input: `{}`})}
			}
			return stepCtxReply{events: stepCtxTextEvents("unreachable")}
		}}
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		resolveCalls := 0
		runtime := agent.New(store, agent.Options{
			Provider: providerImpl,
			Tools:    tool.NewRuntime(tool.Options{Gate: allowAll{}}),
			Logger:   discardAgentLogger(),
			SystemPrompt: func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
				resolveCalls++
				if resolveCalls == 2 {
					cancel()
					return nil, context.Canceled
				}
				return &agent.TurnContext{System: "S1", Model: "p/m1"}, nil
			},
		})
		runtime.Start(runCtx)
		defer func() { _ = runtime.Shutdown(context.Background()) }()

		promptSession(t, store, runtime, session, "interrupt at step 2")
		execution := waitTerminalExecution(t, store, session.ID)
		if execution.Status != protocol.ExecutionStatusInterrupted {
			t.Fatalf("execution = %+v, want interrupted", execution)
		}
		waitClaimReleased(t, store, session.ID)

		events := readAllSessionEvents(t, store, session.ID)
		for typ, want := range map[string]int{
			protocol.EventStepStarted:          1,
			protocol.EventStepEnded:            1,
			protocol.EventInboxDelivered:       1,
			protocol.EventInboxConsumed:        0,
			protocol.EventInboxReset:           1,
			protocol.EventExecutionInterrupted: 1,
			protocol.EventExecutionFailed:      0,
			protocol.EventExecutionSucceeded:   0,
		} {
			if got := countEventType(events, typ); got != want {
				t.Errorf("%s count = %d, want %d", typ, got, want)
			}
		}
		open, err := store.ListInbox(context.Background(), session.ID)
		if err != nil || len(open) != 1 || open[0].State != protocol.InboxStatePending {
			t.Errorf("open inbox = %+v, %v; want one pending reset item", open, err)
		}
		if len(providerImpl.requests()) != 1 {
			t.Errorf("provider requests = %d, want only step 1 ran", len(providerImpl.requests()))
		}
	})
}

// TestStepTurnRequestKeepsCommandOverrideWithinItsTurn proves every Step of a
// command-expanded turn receives the same TurnRequest (so command override
// still applies), while the next ordinary turn does not inherit it.
func TestStepTurnRequestKeepsCommandOverrideWithinItsTurn(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	providerImpl := &stepCtxProvider{reply: func(call int, _ provider.Request) stepCtxReply {
		if call == 1 {
			return stepCtxReply{events: stepCtxToolEvents(provider.ToolCall{ID: "c1", Name: "probe", Input: `{}`})}
		}
		return stepCtxReply{events: stepCtxTextEvents("done")}
	}}
	dyn := &stepCtxDynamic{}
	dyn.set(stepCtxMCPTool{name: "probe"})

	var mu sync.Mutex
	var requests []agent.TurnRequest
	runtime := agent.New(store, agent.Options{
		Provider: providerImpl,
		Tools:    tool.NewRuntime(tool.Options{Gate: allowAll{}, Dynamic: dyn}),
		Logger:   discardAgentLogger(),
		SystemPrompt: func(_ context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
			mu.Lock()
			defer mu.Unlock()
			requests = append(requests, turn)
			return &agent.TurnContext{Model: "p/command-model"}, nil
		},
	})
	runtime.Start(context.Background())
	defer func() { _ = runtime.Shutdown(context.Background()) }()

	ctx := context.Background()
	_, item1, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "expanded command", Delivery: protocol.InboxDeliveryQueue,
		Source: state.InboxSource{Type: state.InboxSourceCommand, ID: "deploy"},
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt command: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	first := waitTerminalExecution(t, store, session.ID)
	if first.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("command execution = %+v, want succeeded", first)
	}
	waitRuntimeIdle(t, runtime, session.ID)

	_, item2, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "ordinary follow-up", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt follow-up: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	second := waitNewTerminalExecution(t, store, session.ID, first.ID)
	if second.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("follow-up execution = %+v, want succeeded", second)
	}

	mu.Lock()
	got := append([]agent.TurnRequest(nil), requests...)
	mu.Unlock()
	if len(got) != 3 {
		t.Fatalf("TurnRequest resolutions = %d, want 2 steps for command turn + 1 for follow-up", len(got))
	}
	for i := 0; i < 2; i++ {
		if got[i].ItemID != item1.ID || got[i].SourceType != state.InboxSourceCommand || got[i].SourceID != "deploy" {
			t.Errorf("command turn step %d TurnRequest = %+v, want item %s command/deploy", i, got[i], item1.ID)
		}
	}
	if got[2].ItemID != item2.ID || got[2].SourceType != "" || got[2].SourceID != "" {
		t.Errorf("follow-up TurnRequest = %+v, want item %s without command source", got[2], item2.ID)
	}
}

func waitRuntimeIdle(t *testing.T, runtime *agent.Runtime, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if !runtime.Active(sessionID) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("runtime stayed active on %s", sessionID)
}

// TestRecoveryExecutionRefreshesContextPerStep protects per-step context
// reload for executions resumed by ResumeSuspended, for both a redelivered
// inbox item and a continuation turn whose item was consumed before crash.
func TestRecoveryExecutionRefreshesContextPerStep(t *testing.T) {
	t.Parallel()

	t.Run("redelivered item refreshes each step without duplicate delivery", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store, _, session := openStore(t)
		item, oldExecID := seedClaimedOpenTurn(t, store, session, "resume work")
		if _, err := agent.Recover(ctx, store, discardAgentLogger()); err != nil {
			t.Fatalf("Recover: %v", err)
		}

		dyn := &stepCtxDynamic{}
		dyn.set(stepCtxMCPTool{name: "probe"})
		providerImpl := &stepCtxProvider{reply: func(call int, _ provider.Request) stepCtxReply {
			if call == 1 {
				return stepCtxReply{events: stepCtxToolEvents(provider.ToolCall{ID: "r1", Name: "probe", Input: `{}`})}
			}
			return stepCtxReply{events: stepCtxTextEvents("resumed done")}
		}}
		var mu sync.Mutex
		var turns []agent.TurnRequest
		runtime := agent.New(store, agent.Options{
			Provider: providerImpl,
			Tools:    tool.NewRuntime(tool.Options{Gate: allowAll{}, Dynamic: dyn}),
			Logger:   discardAgentLogger(),
			SystemPrompt: func(_ context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
				mu.Lock()
				defer mu.Unlock()
				turns = append(turns, turn)
				return &agent.TurnContext{
					System: fmt.Sprintf("REC-SYS-%d", len(turns)),
					Model:  fmt.Sprintf("p/rec-m%d", len(turns)),
				}, nil
			},
		})
		runtime.Start(ctx)
		defer func() { _ = runtime.Shutdown(context.Background()) }()
		if err := runtime.ResumeSuspended(ctx); err != nil {
			t.Fatalf("ResumeSuspended: %v", err)
		}

		done := waitNewTerminalExecution(t, store, session.ID, oldExecID)
		if done.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("resumed execution = %+v, want succeeded", done)
		}
		waitClaimReleased(t, store, session.ID)

		mu.Lock()
		gotTurns := append([]agent.TurnRequest(nil), turns...)
		mu.Unlock()
		if len(gotTurns) != 2 {
			t.Fatalf("recovery TurnRequests = %d, want 2 (one per step)", len(gotTurns))
		}
		for i, turn := range gotTurns {
			if turn.ItemID != item.ID {
				t.Errorf("recovery step %d ItemID = %q, want %s", i, turn.ItemID, item.ID)
			}
		}
		reqs := providerImpl.requests()
		if len(reqs) != 2 || reqs[0].Model != "p/rec-m1" || reqs[1].Model != "p/rec-m2" {
			t.Fatalf("recovery request models = %+v, want rec-m1 then rec-m2", reqs)
		}
		deliveredForNew := 0
		for _, ev := range readAllSessionEvents(t, store, session.ID) {
			if ev.Type != protocol.EventInboxDelivered {
				continue
			}
			var data protocol.InboxDeliveredData
			if err := json.Unmarshal(ev.Data, &data); err != nil {
				t.Fatalf("unmarshal inbox.delivered: %v", err)
			}
			if data.ExecutionID == done.ID {
				deliveredForNew++
			}
		}
		if deliveredForNew != 1 {
			t.Errorf("inbox.delivered for resumed execution = %d, want 1", deliveredForNew)
		}
		assertInboxRowConsumedOnce(t, store, session.ID, item.ID)
	})

	t.Run("consumed item continuation resolves every step with empty item", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store, _, session := openStore(t)
		_, item, err := store.AdmitPrompt(ctx, session.ID,
			state.Prompt{Text: "consumed before crash", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
		if err != nil {
			t.Fatalf("AdmitPrompt: %v", err)
		}
		started, err := store.AppendClaimedBatch(ctx, session.ID,
			eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
			eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: "old"}),
			eventInput(t, protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: item.ID}),
		)
		if err != nil {
			t.Fatalf("AppendClaimedBatch: %v", err)
		}
		oldExecID := started[0].ID
		if _, err := agent.Recover(ctx, store, discardAgentLogger()); err != nil {
			t.Fatalf("Recover: %v", err)
		}

		dyn := &stepCtxDynamic{}
		dyn.set(stepCtxMCPTool{name: "probe"})
		providerImpl := &stepCtxProvider{reply: func(call int, _ provider.Request) stepCtxReply {
			if call == 1 {
				return stepCtxReply{events: stepCtxToolEvents(provider.ToolCall{ID: "r1", Name: "probe", Input: `{}`})}
			}
			return stepCtxReply{events: stepCtxTextEvents("continuation done")}
		}}
		var mu sync.Mutex
		var turns []agent.TurnRequest
		runtime := agent.New(store, agent.Options{
			Provider: providerImpl,
			Tools:    tool.NewRuntime(tool.Options{Gate: allowAll{}, Dynamic: dyn}),
			Logger:   discardAgentLogger(),
			SystemPrompt: func(_ context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
				mu.Lock()
				defer mu.Unlock()
				turns = append(turns, turn)
				n := len(turns)
				return &agent.TurnContext{Model: fmt.Sprintf("p/cont-m%d", n)}, nil
			},
		})
		runtime.Start(ctx)
		defer func() { _ = runtime.Shutdown(context.Background()) }()
		if err := runtime.ResumeSuspended(ctx); err != nil {
			t.Fatalf("ResumeSuspended: %v", err)
		}

		done := waitNewTerminalExecution(t, store, session.ID, oldExecID)
		if done.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("continuation execution = %+v, want succeeded", done)
		}
		waitClaimReleased(t, store, session.ID)

		mu.Lock()
		gotTurns := append([]agent.TurnRequest(nil), turns...)
		mu.Unlock()
		if len(gotTurns) != 2 {
			t.Fatalf("continuation TurnRequests = %d, want 2 (one per step)", len(gotTurns))
		}
		for i, turn := range gotTurns {
			if turn.ItemID != "" || turn.SourceType != "" || turn.SourceID != "" {
				t.Errorf("continuation step %d TurnRequest = %+v, want no inbox item", i, turn)
			}
		}
		reqs := providerImpl.requests()
		if len(reqs) != 2 || reqs[0].Model != "p/cont-m1" || reqs[1].Model != "p/cont-m2" {
			t.Fatalf("continuation request models = %+v, want cont-m1 then cont-m2", reqs)
		}
		events := readAllSessionEvents(t, store, session.ID)
		if got := countEventType(events, protocol.EventInboxConsumed); got != 1 {
			t.Errorf("total inbox.consumed = %d, want original single consumption only", got)
		}
	})
}
