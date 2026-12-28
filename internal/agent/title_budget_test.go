package agent_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

type titleCapProvider struct {
	mu    sync.Mutex
	calls []provider.Request
}

func (p *titleCapProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	p.calls = append(p.calls, req)
	p.mu.Unlock()
	return &titleCapStream{p: p, req: req}, nil
}

func (p *titleCapProvider) titleRequests() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []provider.Request
	for _, r := range p.calls {
		if r.MaxOutputTokens <= 512 || r.Options.ReasoningEffort == "low" {
			out = append(out, r)
		}
	}
	return out
}

type titleCapStream struct {
	p   *titleCapProvider
	req provider.Request
	i   int
}

func (s *titleCapStream) Next(ctx context.Context) (provider.Event, error) {
	// Title requests (identified by user message being title input and small max)
	// return short title; main turn returns immediate text answer.
	if s.req.MaxOutputTokens == 256 || s.req.Options.ReasoningEffort == "low" {
		if s.i == 0 {
			s.i++
			return &provider.TextDelta{Text: "Short label"}, nil
		}
		return &provider.Finish{Reason: "stop"}, nil
	}
	if s.i == 0 {
		s.i++
		return &provider.TextDelta{Text: "Main answer text"}, nil
	}
	return &provider.Finish{Reason: "stop"}, nil
}

func (s *titleCapStream) Close() error { return nil }

type hangingTitleStream struct{}

func (hangingTitleStream) Next(ctx context.Context) (provider.Event, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (hangingTitleStream) Close() error { return nil }

type hangTitleProvider struct {
	mu     sync.Mutex
	reqs   []provider.Request
	starts chan struct{}
}

func (p *hangTitleProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	// Title request has no tools and one user message; main has tools.
	if len(req.Tools) == 0 {
		select {
		case p.starts <- struct{}{}:
		default:
		}
		return hangingTitleStream{}, nil
	}
	return &titleCapStream{req: provider.Request{MaxOutputTokens: 1024}}, nil
}

// Invariant: session title generation uses a small output budget and low
// reasoning effort (never a large multi-thousand token thinking run).
func TestTitleGenerationUsesSmallBudgetAndLowReasoning(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	prov := &titleCapProvider{}
	runtime := agent.New(store, agent.Options{
		Provider: prov,
		Tools:    tool.NewRuntime(tool.Options{Gate: &stepCtxGate{}}),
		TitleContext: func(context.Context, string, string) (*agent.TurnContext, error) {
			return &agent.TurnContext{Model: "p1/model-a", System: "title system", AgentID: "title"}, nil
		},
		SystemPrompt: func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{Model: "p1/model-a", System: "main system", AgentID: "build"}, nil
		},
		Logger: discardAgentLogger(),
	})
	runtime.Start(context.Background())
	t.Cleanup(func() { _ = runtime.Shutdown(context.Background()) })

	promptSession(t, store, runtime, session, "Do a small task")
	exec := waitTerminalExecution(t, store, session.ID)
	if exec.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("main execution status = %s, want succeeded", exec.Status)
	}

	deadline := time.Now().Add(10 * time.Second)
	var reqs []provider.Request
	for time.Now().Before(deadline) {
		reqs = prov.titleRequests()
		if len(reqs) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(reqs) == 0 {
		t.Fatal("no title model request observed")
	}
	if reqs[0].MaxOutputTokens <= 256 || reqs[0].MaxOutputTokens >= 1024 {
		t.Errorf("title MaxOutputTokens = %d, want headroom >256 and side-call safe <1024", reqs[0].MaxOutputTokens)
	}
	if reqs[0].Options.ReasoningEffort != "low" {
		t.Errorf("title ReasoningEffort = %q, want low", reqs[0].Options.ReasoningEffort)
	}
}

// Invariant: shutting down the runtime cancels an in-flight hanging title
// request and does not block waiting for it.
func TestShutdownCancelsHangingBackgroundTitle(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	prov := &hangTitleProvider{starts: make(chan struct{}, 4)}
	runtime := agent.New(store, agent.Options{
		Provider: prov,
		Tools:    tool.NewRuntime(tool.Options{Gate: &stepCtxGate{}}),
		TitleContext: func(context.Context, string, string) (*agent.TurnContext, error) {
			return &agent.TurnContext{Model: "p1/model-a", System: "title"}, nil
		},
		SystemPrompt: func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{Model: "p1/model-a", System: "main"}, nil
		},
		Logger: discardAgentLogger(),
	})
	runtime.Start(context.Background())

	promptSession(t, store, runtime, session, "hello")
	_ = waitTerminalExecution(t, store, session.ID)

	select {
	case <-prov.starts:
	case <-time.After(5 * time.Second):
		_ = runtime.Shutdown(context.Background())
		t.Fatal("background title stream did not start")
	}

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := runtime.Shutdown(ctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2500*time.Millisecond {
		t.Errorf("Shutdown waited %s for hanging title; want prompt cancellation", elapsed)
	}
}
