package agent_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/skill"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// skillToolStore adapts a real skill manager to the tool interface.
type skillToolStore struct {
	manager *skill.Manager
}

func (s *skillToolStore) Lookup(id string) (tool.SkillInfo, bool) {
	found, ok := s.manager.Lookup(id)
	if !ok {
		return tool.SkillInfo{}, false
	}
	return tool.SkillInfo{ID: found.ID, Name: found.Name, Description: found.Description}, true
}

func (s *skillToolStore) Activate(ctx context.Context, sessionID, id string) (*tool.SkillActivation, error) {
	activation, err := s.manager.Activate(ctx, sessionID, id)
	if err != nil {
		return nil, err
	}
	return &tool.SkillActivation{
		ID: activation.Skill.ID, Name: activation.Skill.Name, Body: activation.Skill.Body,
		BaseDir: activation.Skill.BaseDir, Paths: activation.Skill.Paths,
		AlreadyActive: activation.AlreadyActive,
	}, nil
}

func TestTurnPinsTheSystemPrefixAndInjectsSkillBodyAtTheTail(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	storeSkill := &skillToolStore{manager: skill.New(store, []definition.Skill{{
		ID: "pdf", Name: "PDF tools", Body: "Use pdftotext to extract text.",
		BaseDir: "/skills/pdf", Paths: []string{"scripts/extract.sh"},
	}})}
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{
			ID: "call_1", Name: "skill", Input: `{"name":"pdf"}`,
		}}},
		fake.Step{Deltas: []string{"The skill is active."}},
	)
	var resolveCalls int
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.SystemPrompt = func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			resolveCalls++
			return &agent.TurnContext{
				System: "PINNED PREFIX", Model: "pinned/model", AgentID: "build", Skills: storeSkill,
			}, nil
		}
	})
	promptSession(t, store, runtime, session, "Use the PDF skill.")

	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}
	requests := model.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want two steps", len(requests))
	}
	for i, request := range requests {
		if request.System != "PINNED PREFIX" {
			t.Errorf("request %d system = %q, want the pinned prefix", i, request.System)
		}
		if request.Model != "pinned/model" {
			t.Errorf("request %d model = %q, want the pinned model", i, request.Model)
		}
	}
	last := requests[1].Messages[len(requests[1].Messages)-1]
	if last.Role != provider.RoleTool {
		t.Fatalf("last message role = %q, want tool", last.Role)
	}
	if !strings.Contains(last.Text, "Use pdftotext to extract text.") ||
		!strings.Contains(last.Text, "/skills/pdf") {
		t.Errorf("tail message = %q, want the skill body and base directory", last.Text)
	}
	if strings.Contains(requests[1].System, "pdftotext") {
		t.Error("the skill body entered the system prefix, want the tail only")
	}
	if resolveCalls != 1 {
		t.Errorf("system prompt resolved %d times, want once per turn", resolveCalls)
	}
	active, err := store.ListSessionSkills(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListSessionSkills: %v", err)
	}
	if len(active) != 1 || active[0].SkillID != "pdf" {
		t.Errorf("active skills = %+v, want the durable pdf activation", active)
	}
}

func TestSystemPromptIsResolvedAtEveryTurnBoundary(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	model := fake.New(
		fake.Step{Deltas: []string{"first"}},
		fake.Step{Deltas: []string{"second"}},
	)
	var resolveCalls int
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.SystemPrompt = func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			resolveCalls++
			return &agent.TurnContext{System: "PREFIX"}, nil
		}
	})
	promptSession(t, store, runtime, session, "first")
	first := waitTerminalExecution(t, store, session.ID)
	previous := first.ID
	promptSession(t, store, runtime, session, "second")
	waitExecutionAfter(t, store, session.ID, previous)

	if resolveCalls != 2 {
		t.Errorf("system prompt resolved %d times, want once per turn", resolveCalls)
	}
	if requests := model.Requests(); len(requests) != 2 {
		t.Fatalf("provider requests = %d, want one per turn", len(requests))
	}
}

func TestTurnRequestCarriesTheInboxSource(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	model := fake.New(fake.Step{Deltas: []string{"done"}})
	var resolved agent.TurnRequest
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.SystemPrompt = func(_ context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
			resolved = turn
			return &agent.TurnContext{}, nil
		}
	})
	ctx := context.Background()
	message, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text:     "EXPANDED",
		Delivery: protocol.InboxDeliveryQueue,
		Source:   state.InboxSource{Type: state.InboxSourceCommand, ID: "review"},
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	waitTerminalExecution(t, store, session.ID)

	if resolved.SessionID != session.ID || resolved.WorkspaceID != session.WorkspaceID {
		t.Errorf("turn = %+v, want the delivered session and workspace", resolved)
	}
	if resolved.ItemID != message.ID {
		t.Errorf("item = %q, want %q", resolved.ItemID, message.ID)
	}
	if resolved.SourceType != state.InboxSourceCommand || resolved.SourceID != "review" {
		t.Errorf("source = %s/%s, want command/review", resolved.SourceType, resolved.SourceID)
	}
}

func TestAgentProfileFiltersAdvertisedTools(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	model := fake.New(fake.Step{Deltas: []string{"done"}})
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.SystemPrompt = func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{DenyTools: []string{"read", "shell"}}, nil
		}
	})
	promptSession(t, store, runtime, session, "do it")
	waitTerminalExecution(t, store, session.ID)
	requests := model.Requests()
	if len(requests) != 1 {
		t.Fatalf("requests = %d", len(requests))
	}
	for _, definition := range requests[0].Tools {
		if definition.Name == "read" || definition.Name == "shell" {
			t.Errorf("tools = %+v, want the denied tools omitted", requests[0].Tools)
		}
	}
}

func TestAnEmptyToolAllowlistAdvertisesNothing(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	model := fake.New(fake.Step{Deltas: []string{"done"}})
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.SystemPrompt = func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{Tools: []string{}}, nil
		}
	})
	promptSession(t, store, runtime, session, "do it")
	waitTerminalExecution(t, store, session.ID)
	requests := model.Requests()
	if len(requests) != 1 {
		t.Fatalf("requests = %d", len(requests))
	}
	if len(requests[0].Tools) != 0 {
		t.Errorf("tools = %+v, want none for a no-tool profile", requests[0].Tools)
	}
}

func TestAProfileDeniedToolCannotRun(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{
			ID: "call_1", Name: "read", Input: `{"path":"README.md"}`,
		}}},
		fake.Step{Deltas: []string{"done"}},
	)
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.SystemPrompt = func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{DenyTools: []string{"read"}}, nil
		}
	})
	promptSession(t, store, runtime, session, "read it")
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want the turn to continue after the failed call", execution)
	}
	failure := toolFailure(t, store, session.ID, "read")
	if failure.Error.Type != "unknown_tool" {
		t.Errorf("failure = %+v, want unknown_tool", failure)
	}
}
