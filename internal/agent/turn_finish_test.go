package agent_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

type finishScriptProvider struct {
	mu    sync.Mutex
	calls int
	reqs  []provider.Request
	next  func(call int) []provider.Event
}

func (p *finishScriptProvider) Stream(_ context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.reqs = append(p.reqs, req)
	fn := p.next
	p.mu.Unlock()
	return &finishScriptStream{events: fn(call)}, nil
}

func (p *finishScriptProvider) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

type finishScriptStream struct {
	events []provider.Event
	idx    int
}

func (s *finishScriptStream) Next(ctx context.Context) (provider.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.idx < len(s.events) {
		ev := s.events[s.idx]
		s.idx++
		return ev, nil
	}
	return nil, io.EOF
}

func (s *finishScriptStream) Close() error { return nil }

func startFinishTurn(t *testing.T, script func(int) []provider.Event) (*finishScriptProvider, *state.Store, string, *state.Execution) {
	t.Helper()
	store, session := newCompactionSession(t)
	prov := &finishScriptProvider{next: script}
	tools := tool.NewRuntime(tool.Options{Gate: &stepCtxGate{}})
	runtime := agent.New(store, agent.Options{
		Provider: prov,
		Tools:    tools,
		// Isolate P0-2 finish handling from P1-2 post-edit verification gate.
		Harness: agent.HarnessOptions{VerifyEditGuard: boolPtr(false)},
		SystemPrompt: func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{
				System: "test finish system", Model: "p1/model-a", AgentID: "build",
				ContextWindow: 200_000, OutputLimit: 32_000,
				AgentRules: []permission.Rule{{Action: "*", Resource: "*", Effect: permission.Allow, Layer: permission.LayerAgent}},
			}, nil
		},
		Logger: discardAgentLogger(),
	})
	runtime.Start(context.Background())
	t.Cleanup(func() { _ = runtime.Shutdown(context.Background()) })

	promptSession(t, store, runtime, session, "do the task")
	exec := waitTerminalExecution(t, store, session.ID)
	return prov, store, session.ID, exec
}

func userMessageTexts(req provider.Request) []string {
	var out []string
	for _, m := range req.Messages {
		if m.Role == provider.RoleUser {
			out = append(out, m.Text)
		}
	}
	return out
}

func hasUserText(req provider.Request, needle string) bool {
	for _, s := range userMessageTexts(req) {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

// Invariant: a finish_reason=length turn without tool calls is not accepted as
// a completed answer: it persists a continuation prompt into durable history
// and resumes until the model acts and answers normally.
func TestTurnFinishLengthResumesWithDurablePrompt(t *testing.T) {
	t.Parallel()

	prov, _, _, exec := startFinishTurn(t, func(call int) []provider.Event {
		switch call {
		case 1:
			return []provider.Event{&provider.ReasoningDelta{Text: "thinking hard"}, &provider.Finish{Reason: "length"}}
		case 2:
			return []provider.Event{
				&provider.ToolCalls{Calls: []provider.ToolCall{{ID: "call_w", Name: "write", Input: `{"path":"after-length.txt","content":"written"}`}}},
				&provider.Finish{Reason: "tool_calls"},
			}
		default:
			return []provider.Event{&provider.TextDelta{Text: "Finished after resume"}, &provider.Finish{Reason: "stop"}}
		}
	})

	if exec.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution status = %s (code=%s msg=%s), want succeeded", exec.Status, exec.Code, exec.Message)
	}
	if prov.count() != 3 {
		t.Fatalf("provider calls = %d, want 3", prov.count())
	}

	reqs := prov.requestsSnapshot()
	req2HasNudge := false
	for _, s := range userMessageTexts(reqs[1]) {
		if strings.Contains(s, "Output token limit") {
			req2HasNudge = true
		}
	}
	if !req2HasNudge {
		t.Errorf("request 2 user messages missing output-limit continuation prompt: %v", userMessageTexts(reqs[1]))
	}
	// Must survive durable rebuild into the post-tool next step (request 3).
	if !hasUserText(reqs[2], "Output token limit") {
		t.Errorf("request 3 rebuilt durable messages lost the continuation prompt; users=%v", userMessageTexts(reqs[2]))
	}
	// Alternating roles: never two consecutive assistant messages in rebuilt history.
	prevRole := ""
	for _, m := range reqs[2].Messages {
		if m.Role == provider.RoleAssistant && prevRole == string(provider.RoleAssistant) {
			t.Errorf("rebuilt history has consecutive assistant messages without user between them")
		}
		prevRole = string(m.Role)
	}
}

func (p *finishScriptProvider) requestsSnapshot() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]provider.Request(nil), p.reqs...)
}

// Invariant: endless finish_reason=length turns stop after a bounded number
// of continuations and fail with an explicit code instead of looping forever
// or reporting succeeded.
func TestTurnFinishLengthExhaustionFailsExplicitly(t *testing.T) {
	t.Parallel()

	prov, _, _, exec := startFinishTurn(t, func(int) []provider.Event {
		return []provider.Event{&provider.ReasoningDelta{Text: "never finishing"}, &provider.Finish{Reason: "length"}}
	})
	if exec.Status != protocol.ExecutionStatusFailed {
		t.Fatalf("execution status = %s, want failed", exec.Status)
	}
	if exec.Code != "output_token_limit" {
		t.Errorf("failure code = %q, want output_token_limit", exec.Code)
	}
	if prov.count() != 4 {
		t.Errorf("provider calls = %d, want 4 (initial + 3 continuations)", prov.count())
	}
}

// Invariant: a pure-thinking or empty stop response is nudged at most twice to
// either act or answer, and normal non-empty text stop still completes in 1 step.
func TestTurnFinishEmptyResponseHandling(t *testing.T) {
	t.Parallel()

	t.Run("empty reasoning stop nudges then recovers", func(t *testing.T) {
		t.Parallel()
		prov, _, _, exec := startFinishTurn(t, func(call int) []provider.Event {
			if call == 1 {
				return []provider.Event{&provider.ReasoningDelta{Text: "only thoughts"}, &provider.Finish{Reason: "stop"}}
			}
			return []provider.Event{&provider.TextDelta{Text: "Recovered final answer"}, &provider.Finish{Reason: "stop"}}
		})
		if exec.Status != protocol.ExecutionStatusSucceeded || prov.count() != 2 {
			t.Fatalf("status=%s calls=%d, want succeeded in 2 calls", exec.Status, prov.count())
		}
		if !hasUserText(prov.requestsSnapshot()[1], "no answer text") && !hasUserText(prov.requestsSnapshot()[1], "no tool calls") {
			t.Errorf("nudge user message missing in request 2")
		}
	})

	t.Run("empty stop exhausts into failed code not infinite loop", func(t *testing.T) {
		t.Parallel()
		prov, _, _, exec := startFinishTurn(t, func(int) []provider.Event {
			return []provider.Event{&provider.ReasoningDelta{Text: "stuck"}, &provider.Finish{Reason: "stop"}}
		})
		if exec.Status != protocol.ExecutionStatusFailed || exec.Code != "empty_completion" {
			t.Fatalf("status=%s code=%q, want failed/empty_completion", exec.Status, exec.Code)
		}
		if prov.count() != 3 {
			t.Errorf("provider calls = %d, want 3 (initial + 2 nudges)", prov.count())
		}
	})

	t.Run("ordinary non-empty text answer completes in one step", func(t *testing.T) {
		t.Parallel()
		prov, _, _, exec := startFinishTurn(t, func(int) []provider.Event {
			return []provider.Event{&provider.TextDelta{Text: "The answer is 42."}, &provider.Finish{Reason: "stop"}}
		})
		if exec.Status != protocol.ExecutionStatusSucceeded || prov.count() != 1 {
			t.Fatalf("status=%s calls=%d, want succeeded in 1 call for ordinary Q&A text", exec.Status, prov.count())
		}
	})
}

// Invariant: content_filter finish is surfaced as an explicit failure rather
// than a successful turn.
func TestTurnFinishContentFilterFailsExplicitly(t *testing.T) {
	t.Parallel()

	prov, _, _, exec := startFinishTurn(t, func(int) []provider.Event {
		return []provider.Event{&provider.Finish{Reason: "content_filter"}}
	})
	if exec.Status != protocol.ExecutionStatusFailed || exec.Code != "content_filtered" {
		t.Fatalf("status=%s code=%q, want failed/content_filtered", exec.Status, exec.Code)
	}
	if prov.count() != 1 {
		t.Errorf("provider calls = %d, want 1", prov.count())
	}
}

// Invariant: on finish_reason=length with half-truncated tool JSON, the tool
// never runs a file-mutating side effect and the model is prompted to resume.
func TestTurnFinishLengthTruncatedToolCallHasNoSideEffect(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	prov := &finishScriptProvider{next: func(call int) []provider.Event {
		if call == 1 {
			return []provider.Event{
				&provider.ToolCalls{Calls: []provider.ToolCall{{
					ID: "call_trunc", Name: "write",
					Input: `{"path":"should-not-exist.txt","content":"partial`,
				}}},
				&provider.Finish{Reason: "length"},
			}
		}
		return []provider.Event{&provider.TextDelta{Text: "recovered"}, &provider.Finish{Reason: "stop"}}
	}}
	tools := tool.NewRuntime(tool.Options{Gate: &stepCtxGate{}})
	runtime := agent.New(store, agent.Options{
		Provider: prov,
		Tools:    tools,
		// Isolate P0-2 finish handling from P1-2 post-edit verification gate.
		Harness: agent.HarnessOptions{VerifyEditGuard: boolPtr(false)},
		SystemPrompt: func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{
				System: "sys", Model: "p1/model-a", AgentID: "build",
				ContextWindow: 200_000, OutputLimit: 32_000,
				AgentRules: []permission.Rule{{Action: "*", Resource: "*", Effect: permission.Allow, Layer: permission.LayerAgent}},
			}, nil
		},
		Logger: discardAgentLogger(),
	})
	runtime.Start(context.Background())
	t.Cleanup(func() { _ = runtime.Shutdown(context.Background()) })

	promptSession(t, store, runtime, session, "write a file")
	exec := waitTerminalExecution(t, store, session.ID)
	if exec.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("status = %s (code=%s), want succeeded after resume", exec.Status, exec.Code)
	}
	// Even if fake provider feeds broken JSON directly (bypassing adapter filter),
	// strict tool JSON validation must fail it rather than write the file.
	// Workspace root from session:
	ws, err := store.GetWorkspace(context.Background(), session.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws.Root, "should-not-exist.txt")); !os.IsNotExist(err) {
		t.Errorf("truncated write payload created file should-not-exist.txt (err=%v)", err)
	}
	if prov.count() < 2 {
		t.Errorf("expected follow-up model call after tool failure, got %d", prov.count())
	}
}
