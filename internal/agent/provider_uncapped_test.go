package agent_test

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/automation"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// uncappedScriptProvider emits a fixed event sequence on every Stream call.
type uncappedScriptProvider struct {
	events []provider.Event
	calls  atomic.Int64
}

func (p *uncappedScriptProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	p.calls.Add(1)
	copied := append([]provider.Event(nil), p.events...)
	return &uncappedScriptStream{events: copied}, nil
}

type uncappedScriptStream struct {
	events []provider.Event
	idx    int
}

func (s *uncappedScriptStream) Next(ctx context.Context) (provider.Event, error) {
	if s.idx >= len(s.events) {
		return nil, io.EOF
	}
	ev := s.events[s.idx]
	s.idx++
	return ev, nil
}

func (s *uncappedScriptStream) Close() error { return nil }

// uncappedGateProvider blocks every Stream call on a shared release gate and
// counts physical streams currently inside the provider so tests prove true
// parallel admission rather than fast serial completion.
type uncappedGateProvider struct {
	release   chan struct{}
	entered   chan struct{}
	active    atomic.Int64
	maxActive atomic.Int64
	calls     atomic.Int64
}

func (p *uncappedGateProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	p.calls.Add(1)
	p.entered <- struct{}{}
	cur := p.active.Add(1)
	for {
		m := p.maxActive.Load()
		if cur <= m || p.maxActive.CompareAndSwap(m, cur) {
			break
		}
	}
	defer p.active.Add(-1)
	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &uncappedScriptStream{events: []provider.Event{
		&provider.TextDelta{Text: "subagent work finished"},
		&provider.Finish{Reason: "stop"},
	}}, nil
}

// Invariant (ADR-0040, reverses ADR-0036 default hard budgets): an automation
// turn whose single physical stream reports 17,000,000 total tokens — well
// above the removed 15,000,000 DefaultAutomationBudget — completes normally
// with execution.succeeded, one model call, and its text persisted. It never
// fails with budget_exceeded and never emits execution.failed.
func TestAutomationTurnExceedingFormer15MillionTokenBudgetStillSucceeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	store, base := newCompactionSession(t)
	sess, err := store.CreateSession(ctx, base.WorkspaceID, "automation budget removal test")
	if err != nil {
		t.Fatal(err)
	}

	service := automation.New(store, nil, automation.Options{})
	task, err := service.Create(ctx, automation.CreateInput{
		WorkspaceID: sess.WorkspaceID, Title: "Token budget removal check", Prompt: "Run",
		CronExpr: "0 9 * * *", Recurring: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	runID := protocol.AutomationRunID(task.ID, 1_730_000_000_000)

	prov := &uncappedScriptProvider{events: []provider.Event{
		&provider.TextDelta{Text: "automation completed"},
		&provider.Usage{InputTokens: 16_000_000, OutputTokens: 1_000_000, TotalTokens: 17_000_000},
		&provider.Finish{Reason: "stop"},
	}}
	rt := startRuntime(t, store, prov, nil)

	if _, _, err := store.AdmitPrompt(ctx, sess.ID, state.Prompt{
		Text:     "Run scheduled task",
		Delivery: protocol.InboxDeliveryQueue,
		Source:   state.InboxSource{Type: state.InboxSourceAutomation, ID: runID},
	}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	rt.Wake(ctx, sess.ID, sess.WorkspaceID)

	ex := waitTerminalExecution(t, store, sess.ID)
	if ex.Status != protocol.ExecutionStatusSucceeded || ex.Code == "budget_exceeded" {
		t.Fatalf("execution = status=%s code=%s msg=%q, want succeeded without budget_exceeded after 17M tokens", ex.Status, ex.Code, ex.Message)
	}
	if got := prov.calls.Load(); got != 1 {
		t.Fatalf("provider Stream calls = %d, want 1", got)
	}
	msgs, err := store.ListMessages(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	assistantText := ""
	for _, m := range msgs {
		if m.Role == protocol.MessageRoleAssistant {
			assistantText += m.Text
		}
	}
	if !strings.Contains(assistantText, "automation completed") {
		t.Fatalf("assistant text = %q, want persisted completion text", assistantText)
	}
	events, err := store.ReadEvents(ctx, sess.ID, 0, 1<<62, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	failedEvents := 0
	succeededEvents := 0
	for _, ev := range events {
		if ev.Type == protocol.EventExecutionFailed {
			failedEvents++
		}
		if ev.Type == protocol.EventExecutionSucceeded {
			succeededEvents++
		}
	}
	if failedEvents != 0 || succeededEvents != 1 {
		t.Fatalf("durable execution events: failed=%d succeeded=%d, want 0 and 1", failedEvents, succeededEvents)
	}
}

// Invariant (ADR-0040, reverses ADR-0036 strict provider cap): eight depth-1
// subagent turns on the same provider (default options, no Go opt-out) ALL open
// physical model streams inside the provider simultaneously while the streams
// are held open — max in-provider concurrency == 8, none queued at a 4-cap — and
// all eight succeed with exactly one stream per child and zero title calls.
func TestEightSubagentStreamsRunConcurrentlyAboveFormerFourCap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	store, base := newCompactionSession(t)
	parent, err := store.CreateSession(ctx, base.WorkspaceID, "fixed parent title")
	if err != nil {
		t.Fatal(err)
	}
	prov := &uncappedGateProvider{
		release: make(chan struct{}),
		entered: make(chan struct{}, 64),
	}
	rt := startRuntime(t, store, prov, nil)

	const children = 8
	sessions := make([]*state.Session, 0, children)
	for i := 0; i < children; i++ {
		child, err := store.CreateChildSession(ctx, parent.ID, "fixed child title", "build")
		if err != nil {
			t.Fatal(err)
		}
		if child.Depth != 1 {
			t.Fatalf("child depth = %d, want 1 (strict class under ADR-0036)", child.Depth)
		}
		sessions = append(sessions, child)
	}
	for _, child := range sessions {
		if _, _, err := store.AdmitPrompt(ctx, child.ID, state.Prompt{
			Text:     "do work",
			Delivery: protocol.InboxDeliveryQueue,
		}, state.DefaultInboxLimit); err != nil {
			t.Fatal(err)
		}
		rt.Wake(ctx, child.ID, child.WorkspaceID)
	}

	received := 0
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for received < children {
		select {
		case <-prov.entered:
			received++
		case <-timer.C:
			t.Fatalf("only %d/%d subagent model streams reached provider before deadline (provider admission cap still active?)", received, children)
		}
	}

	// All 8 are still blocked on the release gate inside Stream, so exactly 8
	// provider calls and peak concurrency 8 are observed right now.
	if got := prov.calls.Load(); got != children {
		t.Fatalf("provider Stream calls while all held = %d, want %d", got, children)
	}
	if got := prov.maxActive.Load(); got != children {
		t.Fatalf("max concurrent streams inside provider = %d, want %d", got, children)
	}

	close(prov.release)
	var wg sync.WaitGroup
	errs := make(chan error, children)
	for _, child := range sessions {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				ex, err := store.LatestExecution(context.Background(), id)
				if err == nil && ex != nil && ex.Status != protocol.ExecutionStatusRunning {
					if ex.Status != protocol.ExecutionStatusSucceeded {
						errs <- fmt.Errorf("child %s status=%s code=%s msg=%s", id, ex.Status, ex.Code, ex.Message)
						return
					}
					errs <- nil
					return
				}
				time.Sleep(3 * time.Millisecond)
			}
			errs <- fmt.Errorf("child %s never reached terminal execution", id)
		}(child.ID)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if got := prov.calls.Load(); got != children {
		t.Fatalf("total provider Stream calls = %d, want %d (no title/retry extra calls)", got, children)
	}
}
