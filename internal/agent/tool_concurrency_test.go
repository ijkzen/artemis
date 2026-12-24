package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// scriptedStream serves provider events from a per-attempt callback. Only the
// stream reader goroutine calls Next and Close.
type scriptedStream struct {
	next func(ctx context.Context, index int) (provider.Event, error)
	idx  int
}

func (s *scriptedStream) Next(ctx context.Context) (provider.Event, error) {
	event, err := s.next(ctx, s.idx)
	if err == nil {
		s.idx++
	}
	return event, err
}

func (s *scriptedStream) Close() error { return nil }

type scriptedProvider struct {
	mu        sync.Mutex
	requests  []provider.Request
	streamFor func(call int, req provider.Request) provider.Stream
}

func (p *scriptedProvider) Stream(_ context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	call := len(p.requests)
	p.requests = append(p.requests, req)
	p.mu.Unlock()
	return p.streamFor(call, req), nil
}

func (p *scriptedProvider) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.requests)
}

func (p *scriptedProvider) request(i int) provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.requests[i]
}

// eventSequence builds a stream callback that returns fixed events by index
// and delegates later reads to tail (or io.EOF when tail is nil).
func eventSequence(events []provider.Event, tail func(ctx context.Context) (provider.Event, error)) func(context.Context, int) (provider.Event, error) {
	return func(ctx context.Context, index int) (provider.Event, error) {
		if index < len(events) {
			return events[index], nil
		}
		if tail != nil {
			return tail(ctx)
		}
		return nil, io.EOF
	}
}

// planTool adapts a function to tool.Tool so tests exercise the real
// tool.Runtime.Execute path: Prepare, gate Authorize, and Run.
type planTool struct {
	name    string
	prepare func(input json.RawMessage) (*tool.Plan, error)
}

func (t *planTool) Name() string                 { return t.name }
func (t *planTool) Description() string          { return "test tool " + t.name }
func (t *planTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *planTool) Prepare(input json.RawMessage, _ *tool.Env) (*tool.Plan, error) {
	return t.prepare(input)
}

type recordingGate struct {
	mu    sync.Mutex
	calls []string // "tool/toolCallID" in call order
	allow func(req permission.Request) error
}

func (g *recordingGate) Authorize(_ context.Context, req permission.Request) error {
	g.mu.Lock()
	g.calls = append(g.calls, req.Tool+"/"+req.ToolCallID)
	g.mu.Unlock()
	if g.allow != nil {
		return g.allow(req)
	}
	return nil
}

func (g *recordingGate) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.calls)
}

func startStreamingToolRuntime(t *testing.T, store *state.Store, model provider.Provider, tools []tool.Tool,
	gate tool.Authorizer, tweak func(*agent.Options)) *agent.Runtime {
	t.Helper()
	if gate == nil {
		gate = allowAll{}
	}
	toolRuntime := tool.NewRuntime(tool.Options{Tools: tools, Gate: gate})
	opts := agent.Options{
		Provider:   model,
		Tools:      toolRuntime,
		RetryDelay: func(int) time.Duration { return time.Millisecond },
	}
	if tweak != nil {
		tweak(&opts)
	}
	runtime := agent.New(store, opts)
	runtime.Start(context.Background())
	t.Cleanup(func() { _ = runtime.Shutdown(context.Background()) })
	return runtime
}

func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func receiveUnit(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func receiveString(t *testing.T, ch <-chan string, what string) string {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return ""
	}
}

func receiveEvent(t *testing.T, sub *state.Subscription, match func(state.Event) bool) state.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		event, ok := sub.Recv(ctx)
		if !ok {
			t.Fatal("subscription closed or timed out waiting for matching event")
		}
		if match(event) {
			return event
		}
	}
}

func waitToolSuccessID(t *testing.T, sub *state.Subscription, toolCallID string) state.Event {
	t.Helper()
	return receiveEvent(t, sub, func(event state.Event) bool {
		if event.Type != protocol.EventToolSuccess {
			return false
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		return err == nil && data.(*protocol.ToolSuccessData).ToolCallID == toolCallID
	})
}

func allEvents(t *testing.T, store *state.Store, sessionID string) []state.Event {
	t.Helper()
	ctx := context.Background()
	watermark, err := store.Watermark(ctx, sessionID)
	if err != nil {
		t.Fatalf("Watermark: %v", err)
	}
	events, err := store.ReadEvents(ctx, sessionID, 0, watermark, 10_000)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	return events
}

type toolFactSummary struct {
	called     []*protocol.ToolCalledData
	calledSeq  []int64
	terminals  map[string][]int64 // toolCallID -> seqs of success/failed
	failTypes  map[string][]string
	endSeqs    map[int64][]int64 // step -> step.ended seqs
	startSeqs  map[int64][]int64 // step -> step.started seqs
	endedCount int
}

func summarizeToolEvents(t *testing.T, events []state.Event) *toolFactSummary {
	t.Helper()
	s := &toolFactSummary{
		terminals: map[string][]int64{},
		failTypes: map[string][]string{},
		endSeqs:   map[int64][]int64{},
		startSeqs: map[int64][]int64{},
	}
	for _, event := range events {
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		switch typed := data.(type) {
		case *protocol.ToolCalledData:
			s.called = append(s.called, typed)
			s.calledSeq = append(s.calledSeq, event.Seq)
		case *protocol.ToolSuccessData:
			s.terminals[typed.ToolCallID] = append(s.terminals[typed.ToolCallID], event.Seq)
		case *protocol.ToolFailedData:
			s.terminals[typed.ToolCallID] = append(s.terminals[typed.ToolCallID], event.Seq)
			s.failTypes[typed.ToolCallID] = append(s.failTypes[typed.ToolCallID], typed.Error.Type)
		case *protocol.StepStartedData:
			s.startSeqs[typed.Step] = append(s.startSeqs[typed.Step], event.Seq)
		case *protocol.StepEndedData:
			s.endedCount++
			s.endSeqs[typed.Step] = append(s.endSeqs[typed.Step], event.Seq)
		}
	}
	return s
}

func strictlyAscending(seqs ...int64) bool {
	for i := 1; i < len(seqs); i++ {
		if seqs[i-1] >= seqs[i] {
			return false
		}
	}
	return true
}

// assistantToolExchangeMessages returns the tool call IDs on the assistant
// message carrying tool calls and the tool result messages following it.
func assistantToolExchangeMessages(t *testing.T, req provider.Request) ([]string, []provider.Message) {
	t.Helper()
	for i := range req.Messages {
		msg := req.Messages[i]
		if msg.Role != provider.RoleAssistant || len(msg.ToolCalls) == 0 {
			continue
		}
		ids := make([]string, len(msg.ToolCalls))
		for j, call := range msg.ToolCalls {
			ids[j] = call.ID
		}
		var results []provider.Message
		for _, later := range req.Messages[i+1:] {
			if later.Role != provider.RoleTool {
				break
			}
			results = append(results, later)
		}
		return ids, results
	}
	t.Fatal("request has no assistant message with tool calls")
	return nil, nil
}

// Invariant: tool.called is durable and the tool runs before the provider
// stream emits Finish or even advances past its next event.
func TestStreamingToolStartsBeforeStreamFinish(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	streamWaiting := make(chan struct{})
	allowFinish := make(chan struct{})
	releaseTool := make(chan struct{})
	toolStarted := make(chan struct{})

	model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call == 1 {
			return &scriptedStream{next: eventSequence([]provider.Event{
				&provider.TextDelta{Text: "after tools"},
				&provider.Finish{Reason: "stop"},
			}, nil)}
		}
		return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
			switch index {
			case 0:
				return &provider.ToolCalls{Calls: []provider.ToolCall{{
					ID: "prov-first", Name: "early_tool", Input: `{"x":1}`,
				}}}, nil
			case 1:
				close(streamWaiting)
				select {
				case <-allowFinish:
					return &provider.Finish{Reason: "tool_calls"}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			default:
				return nil, io.EOF
			}
		}}
	}}

	var runCount atomic.Int32
	earlyTool := &planTool{name: "early_tool", prepare: func(json.RawMessage) (*tool.Plan, error) {
		return &tool.Plan{Run: func(context.Context) (*tool.Result, error) {
			runCount.Add(1)
			close(toolStarted)
			<-releaseTool
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "early result"}}}, nil
		}}, nil
	}}

	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{earlyTool}, nil, nil)
	promptSession(t, store, runtime, session, "start")

	// Neither release channel is closed yet: the tool started while the
	// stream is still open before Finish.
	waitSignal(t, toolStarted, "tool start before Finish")
	waitSignal(t, streamWaiting, "stream parked before Finish")

	exchanges, err := store.ToolExchanges(context.Background(), session.ID)
	if err != nil || len(exchanges) != 1 {
		t.Fatalf("exchanges = %+v, %v; want one durable tool.called", exchanges, err)
	}
	if exchanges[0].ProviderCallID != "prov-first" || exchanges[0].Status != "" {
		t.Fatalf("exchange = %+v, want running call with provider ID prov-first", exchanges[0])
	}
	summary := summarizeToolEvents(t, allEvents(t, store, session.ID))
	if summary.endedCount != 0 {
		t.Fatalf("step.ended count = %d while stream is unfinished, want 0", summary.endedCount)
	}

	close(releaseTool)
	close(allowFinish)
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}
	if runCount.Load() != 1 || model.calls() != 2 {
		t.Fatalf("run count = %d, model calls = %d; want 1 and 2", runCount.Load(), model.calls())
	}
	finalSummary := summarizeToolEvents(t, allEvents(t, store, session.ID))
	callID := exchanges[0].ToolCallID
	if len(finalSummary.terminals[callID]) != 1 ||
		len(finalSummary.startSeqs[1]) != 1 || len(finalSummary.endSeqs[1]) != 1 {
		t.Fatalf("summary = %+v, want one terminal and one step 1 start/end", finalSummary)
	}
	if !strictlyAscending(finalSummary.startSeqs[1][0], finalSummary.calledSeq[0],
		finalSummary.terminals[callID][0], finalSummary.endSeqs[1][0]) {
		t.Errorf("step 1 events out of order: %+v", finalSummary)
	}
}

// Invariant: multiple calls in one ToolCalls event run concurrently, a call's
// Prepare/gate/Run happen once, and the next step waits for every tool and
// feeds results back in call order rather than completion order.
func TestConcurrentToolsOverlapAndNextStepWaitsForAll(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()

	entered := make(chan string, 4)
	releaseA := make(chan struct{})
	releaseB := make(chan struct{})
	var prepareA, prepareB atomic.Int32
	gate := &recordingGate{}

	model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call == 1 {
			return &scriptedStream{next: eventSequence([]provider.Event{
				&provider.TextDelta{Text: "done"},
				&provider.Finish{Reason: "stop"},
			}, nil)}
		}
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.ToolCalls{Calls: []provider.ToolCall{
				{ID: "prov-a", Name: "blocker", Input: `{"slot":"a"}`},
				{ID: "prov-b", Name: "blocker", Input: `{"slot":"b"}`},
			}},
			&provider.Finish{Reason: "tool_calls"},
		}, nil)}
	}}

	blocker := &planTool{name: "blocker", prepare: func(input json.RawMessage) (*tool.Plan, error) {
		var parsed struct {
			Slot string `json:"slot"`
		}
		_ = json.Unmarshal(input, &parsed)
		slot, release := parsed.Slot, releaseA
		if slot == "b" {
			prepareB.Add(1)
			release = releaseB
		} else {
			prepareA.Add(1)
		}
		return &tool.Plan{
			Checks: []permission.Check{{Action: "block", Resource: slot}},
			Run: func(ctx context.Context) (*tool.Result, error) {
				entered <- slot
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "result-" + slot}}}, nil
			},
		}, nil
	}}

	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{blocker}, gate, nil)
	promptSession(t, store, runtime, session, "run both")

	// Both Run bodies are entered before either release channel is closed:
	// sequential execution could never reach the second entry.
	first := receiveString(t, entered, "first tool entry")
	second := receiveString(t, entered, "second tool entry")
	if (first != "a" || second != "b") && (first != "b" || second != "a") {
		t.Fatalf("entered slots = %q, %q; want a and b", first, second)
	}

	exchanges, err := store.ToolExchanges(ctx, session.ID)
	if err != nil || len(exchanges) != 2 {
		t.Fatalf("exchanges = %+v, %v; want 2", exchanges, err)
	}
	idA, idB := exchanges[0].ToolCallID, exchanges[1].ToolCallID
	if exchanges[0].ProviderCallID != "prov-a" || exchanges[1].ProviderCallID != "prov-b" {
		t.Fatalf("called order = %+v, want provider order prov-a, prov-b", exchanges)
	}

	// Finish B first and wait until B's terminal fact is durable.
	close(releaseB)
	waitToolSuccessID(t, sub, idB)

	// At this exact point B is durable-terminal and A is still blocked on its
	// open release channel, so no next step or step.ended may exist yet.
	if model.calls() != 1 {
		t.Fatalf("provider calls = %d before A finished, want 1 (next step must wait)", model.calls())
	}
	midSummary := summarizeToolEvents(t, allEvents(t, store, session.ID))
	if midSummary.endedCount != 0 || len(midSummary.terminals[idA]) != 0 || len(midSummary.terminals[idB]) != 1 {
		t.Fatalf("mid summary = %+v, want B terminal only and no step.ended", midSummary)
	}

	close(releaseA)
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}
	if prepareA.Load() != 1 || prepareB.Load() != 1 || gate.count() != 2 {
		t.Errorf("prepare A/B = %d/%d, gate calls = %d; want 1, 1, 2", prepareA.Load(), prepareB.Load(), gate.count())
	}

	finalSummary := summarizeToolEvents(t, allEvents(t, store, session.ID))
	if len(finalSummary.terminals[idA]) != 1 || len(finalSummary.terminals[idB]) != 1 ||
		finalSummary.endedCount != 2 || len(finalSummary.startSeqs[2]) != 1 {
		t.Fatalf("final summary = %+v, want one terminal per call and two clean steps", finalSummary)
	}
	orderedSteps := strictlyAscending(finalSummary.calledSeq[0], finalSummary.calledSeq[1],
		finalSummary.terminals[idA][0], finalSummary.endSeqs[1][0], finalSummary.startSeqs[2][0]) &&
		finalSummary.terminals[idB][0] < finalSummary.endSeqs[1][0]
	if !orderedSteps {
		t.Errorf("step boundaries do not wrap tool facts in order: %+v", finalSummary)
	}

	callIDs, results := assistantToolExchangeMessages(t, model.request(1))
	if len(callIDs) != 2 || callIDs[0] != "prov-a" || callIDs[1] != "prov-b" ||
		len(results) != 2 || results[0].ToolCallID != "prov-a" || results[0].Text != "result-a" ||
		results[1].ToolCallID != "prov-b" || results[1].Text != "result-b" {
		t.Errorf("next request tool exchange = %v / %+v, want prov-a, prov-b with results a then b", callIDs, results)
	}
}

// Invariant: multiple ToolCalls events and out-of-order completion keep
// tool.called and the durable conversation in provider order, and map an empty
// provider call ID to the internal call_ ID in both directions.
func TestConcurrentResultsPreserveProviderConversationOrder(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()

	entered := make(chan int, 4)
	release := []chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call == 1 {
			return &scriptedStream{next: eventSequence([]provider.Event{
				&provider.TextDelta{Text: "done"},
				&provider.Finish{Reason: "stop"},
			}, nil)}
		}
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.ToolCalls{Calls: []provider.ToolCall{
				{ID: "p1", Name: "ordered", Input: `{"slot":0}`},
				{ID: "", Name: "ordered", Input: `{"slot":1}`},
			}},
			&provider.ToolCalls{Calls: []provider.ToolCall{
				{ID: "p3", Name: "ordered", Input: `{"slot":2}`},
			}},
			&provider.Finish{Reason: "tool_calls"},
		}, nil)}
	}}

	ordered := &planTool{name: "ordered", prepare: func(input json.RawMessage) (*tool.Plan, error) {
		var parsed struct {
			Slot int `json:"slot"`
		}
		_ = json.Unmarshal(input, &parsed)
		slot := parsed.Slot
		return &tool.Plan{Run: func(ctx context.Context) (*tool.Result, error) {
			entered <- slot
			select {
			case <-release[slot]:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text",
				Text: fmt.Sprintf("result-%d", slot)}}}, nil
		}}, nil
	}}

	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{ordered}, nil, nil)
	promptSession(t, store, runtime, session, "ordered tools")
	for range 3 {
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for tool entry")
		}
	}

	exchanges, err := store.ToolExchanges(context.Background(), session.ID)
	if err != nil || len(exchanges) != 3 {
		t.Fatalf("exchanges = %+v, %v; want 3", exchanges, err)
	}
	id0, id1, id2 := exchanges[0].ToolCallID, exchanges[1].ToolCallID, exchanges[2].ToolCallID
	if id1 == "" || exchanges[0].ProviderCallID != "p1" || exchanges[2].ProviderCallID != "p3" {
		t.Fatalf("exchanges provider IDs = %+v, want p1, empty, p3", exchanges)
	}

	// Complete strictly in reverse order: 2, 1, 0. Each wait consumes the
	// subscription stream until that call's durable terminal fact arrives.
	for _, releaseCall := range []struct {
		slot int
		id   string
	}{{2, id2}, {1, id1}, {0, id0}} {
		close(release[releaseCall.slot])
		waitToolSuccessID(t, sub, releaseCall.id)
	}

	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}

	summary := summarizeToolEvents(t, allEvents(t, store, session.ID))
	termSeq := func(id string) int64 { return summary.terminals[id][0] }
	if !strictlyAscending(summary.calledSeq[0], summary.calledSeq[1], summary.calledSeq[2],
		termSeq(id2), termSeq(id1), termSeq(id0)) {
		t.Errorf("expected called order 0,1,2 and terminal order 2,1,0: called=%v term0=%d term1=%d term2=%d",
			summary.calledSeq, termSeq(id0), termSeq(id1), termSeq(id2))
	}

	callIDs, results := assistantToolExchangeMessages(t, model.request(1))
	wantIDs := []string{"p1", id1, "p3"}
	if len(callIDs) != 3 || len(results) != 3 {
		t.Fatalf("call IDs / results = %v / %d, want 3", callIDs, len(results))
	}
	for i := range wantIDs {
		if callIDs[i] != wantIDs[i] || results[i].ToolCallID != wantIDs[i] ||
			results[i].Text != fmt.Sprintf("result-%d", i) {
			t.Errorf("position %d = call %s result (%s, %s), want %s with result-%d",
				i, callIDs[i], results[i].ToolCallID, results[i].Text, wantIDs[i], i)
		}
	}
}

// Invariant: provider failure after tools started cancels unfinished tools,
// writes exactly one terminal fact per called even on a retryable error, never
// retries the provider stream, and closes step boundaries after tools settle.
func TestProviderFailureCancelsToolsWithoutRetry(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	entered := make(chan struct{}, 4)
	failStream := make(chan struct{})
	var prepareCount, runCount atomic.Int32
	gate := &recordingGate{}

	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
			if index == 0 {
				return &provider.ToolCalls{Calls: []provider.ToolCall{
					{ID: "fail-1", Name: "hanging", Input: `{"a":1}`},
					{ID: "fail-2", Name: "hanging", Input: `{"a":2}`},
				}}, nil
			}
			select {
			case <-failStream:
				return nil, &provider.Error{Code: provider.CodeRateLimited, Message: "overloaded", Retryable: true}
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
	}}

	hanging := &planTool{name: "hanging", prepare: func(json.RawMessage) (*tool.Plan, error) {
		prepareCount.Add(1)
		return &tool.Plan{
			Checks: []permission.Check{{Action: "hang", Resource: "test"}},
			Run: func(ctx context.Context) (*tool.Result, error) {
				runCount.Add(1)
				entered <- struct{}{}
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}, nil
	}}

	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{hanging}, gate,
		func(o *agent.Options) { o.MaxRetries = 4 })
	promptSession(t, store, runtime, session, "fail after tools")
	receiveUnit(t, entered, "first hanging tool")
	receiveUnit(t, entered, "second hanging tool")
	close(failStream)

	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusFailed || execution.Code != provider.CodeRateLimited {
		t.Fatalf("execution = %+v, want failed with code %s", execution, provider.CodeRateLimited)
	}
	if model.calls() != 1 {
		t.Errorf("provider calls = %d, want 1 (no retry after tool calls started)", model.calls())
	}
	if prepareCount.Load() != 2 || runCount.Load() != 2 || gate.count() != 2 {
		t.Errorf("prepare/run/gate = %d/%d/%d, want 2 each", prepareCount.Load(), runCount.Load(), gate.count())
	}
	open, err := store.OpenToolCalls(ctx, session.ID)
	if err != nil || len(open) != 0 {
		t.Fatalf("open tool calls = %+v, %v; want none", open, err)
	}

	summary := summarizeToolEvents(t, allEvents(t, store, session.ID))
	if len(summary.called) != 2 || summary.endedCount != 1 ||
		len(summary.startSeqs[1]) != 1 || len(summary.endSeqs[1]) != 1 {
		t.Fatalf("summary = %+v, want two called and one step boundary pair", summary)
	}
	for i, called := range summary.called {
		terms := summary.terminals[called.ToolCallID]
		if len(terms) != 1 || summary.failTypes[called.ToolCallID][0] != "aborted" {
			t.Errorf("call %s terminals = %v (%v), want exactly one aborted failure", called.ToolCallID, terms, summary.failTypes[called.ToolCallID])
			continue
		}
		if !strictlyAscending(summary.startSeqs[1][0], summary.calledSeq[i], terms[0], summary.endSeqs[1][0]) {
			t.Errorf("call %s facts not wrapped by step start/end", called.ToolCallID)
		}
	}
}

// Invariant: user interrupt and server shutdown cancel running tools and the
// stream, leaving every called fact with exactly one aborted terminal fact
// before step.ended and execution.interrupted.
func TestInterruptAndShutdownSettleRunningToolsExactlyOnce(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		wantReason protocol.InterruptReason
	}{
		{name: "interrupt", wantReason: protocol.InterruptReasonUser},
		{name: "shutdown", wantReason: protocol.InterruptReasonShutdown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store, session := newCompactionSession(t)
			entered := make(chan struct{}, 4)
			var prepareCount, runCount atomic.Int32
			gate := &recordingGate{}

			model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
				return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
					if index == 0 {
						return &provider.ToolCalls{Calls: []provider.ToolCall{
							{ID: "stop-1", Name: "stoppable", Input: `{"n":1}`},
							{ID: "stop-2", Name: "stoppable", Input: `{"n":2}`},
						}}, nil
					}
					<-ctx.Done()
					return nil, ctx.Err()
				}}
			}}
			stoppable := &planTool{name: "stoppable", prepare: func(json.RawMessage) (*tool.Plan, error) {
				prepareCount.Add(1)
				return &tool.Plan{
					Checks: []permission.Check{{Action: "stop", Resource: "test"}},
					Run: func(ctx context.Context) (*tool.Result, error) {
						runCount.Add(1)
						entered <- struct{}{}
						<-ctx.Done()
						return nil, ctx.Err()
					},
				}, nil
			}}

			var runtime *agent.Runtime
			if tc.name == "shutdown" {
				tools := tool.NewRuntime(tool.Options{Tools: []tool.Tool{stoppable}, Gate: gate})
				runtime = agent.New(store, agent.Options{
					Provider: model, Tools: tools,
					RetryDelay: func(int) time.Duration { return time.Millisecond },
				})
				runtime.Start(ctx)
				t.Cleanup(func() { _ = runtime.Shutdown(context.Background()) })
			} else {
				runtime = startStreamingToolRuntime(t, store, model, []tool.Tool{stoppable}, gate, nil)
			}

			promptSession(t, store, runtime, session, "stop me")
			receiveUnit(t, entered, "first tool entry")
			receiveUnit(t, entered, "second tool entry")

			var execution *state.Execution
			if tc.name == "interrupt" {
				if !runtime.Interrupt(session.ID) {
					t.Fatal("Interrupt reported no active execution")
				}
				execution = waitTerminalExecution(t, store, session.ID)
			} else {
				if err := runtime.Shutdown(context.Background()); err != nil {
					t.Fatalf("Shutdown: %v", err)
				}
				latest, err := store.LatestExecution(ctx, session.ID)
				if err != nil {
					t.Fatalf("LatestExecution: %v", err)
				}
				execution = latest
			}

			if execution.Status != protocol.ExecutionStatusInterrupted || execution.Reason != tc.wantReason {
				t.Fatalf("execution = %+v, want interrupted/%s", execution, tc.wantReason)
			}
			if model.calls() != 1 || prepareCount.Load() != 2 || runCount.Load() != 2 || gate.count() != 2 {
				t.Errorf("calls: model=%d prepare=%d run=%d gate=%d, want 1, 2, 2, 2",
					model.calls(), prepareCount.Load(), runCount.Load(), gate.count())
			}
			open, err := store.OpenToolCalls(ctx, session.ID)
			if err != nil || len(open) != 0 {
				t.Fatalf("open calls = %+v, %v; want none", open, err)
			}

			summary := summarizeToolEvents(t, allEvents(t, store, session.ID))
			if len(summary.called) != 2 || summary.endedCount != 1 || len(summary.endSeqs[1]) != 1 {
				t.Fatalf("summary = %+v, want two called and one step.ended", summary)
			}
			for i, called := range summary.called {
				terms := summary.terminals[called.ToolCallID]
				if len(terms) != 1 || summary.failTypes[called.ToolCallID][0] != "aborted" {
					t.Errorf("call %s terminals = %v, want one aborted failure", called.ToolCallID, terms)
					continue
				}
				if !strictlyAscending(summary.startSeqs[1][0], summary.calledSeq[i], terms[0], summary.endSeqs[1][0]) {
					t.Errorf("call %s facts not wrapped by step start/end", called.ToolCallID)
				}
			}
		})
	}
}

// Invariant: permission_rejected (a reject carrying feedback) and a
// model-facing question_dismissed failure remain tool results that neither
// interrupt siblings nor stop the next step.
func TestFeedbackRejectionAndQuestionDismissalStayToolResults(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	gate := &recordingGate{allow: func(req permission.Request) error {
		if req.Tool == "guarded" {
			return &permission.RejectedError{Message: "user declined"}
		}
		return nil
	}}
	var guardedRun, askerRun, workerRun atomic.Int32

	withCheck := func(run func(ctx context.Context) (*tool.Result, error)) func(json.RawMessage) (*tool.Plan, error) {
		return func(json.RawMessage) (*tool.Plan, error) {
			return &tool.Plan{
				Checks: []permission.Check{{Action: "use", Resource: "resource"}},
				Run:    run,
			}, nil
		}
	}
	tools := []tool.Tool{
		&planTool{name: "guarded", prepare: withCheck(func(context.Context) (*tool.Result, error) {
			guardedRun.Add(1)
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "should not run"}}}, nil
		})},
		&planTool{name: "asker", prepare: withCheck(func(context.Context) (*tool.Result, error) {
			askerRun.Add(1)
			return nil, &tool.Error{Type: "question_dismissed", Message: "question dismissed"}
		})},
		&planTool{name: "worker", prepare: withCheck(func(context.Context) (*tool.Result, error) {
			workerRun.Add(1)
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "worker ok"}}}, nil
		})},
	}

	model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call == 1 {
			return &scriptedStream{next: eventSequence([]provider.Event{
				&provider.TextDelta{Text: "continued"},
				&provider.Finish{Reason: "stop"},
			}, nil)}
		}
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.ToolCalls{Calls: []provider.ToolCall{
				{ID: "q-rej", Name: "guarded", Input: `{}`},
				{ID: "q-ask", Name: "asker", Input: `{}`},
				{ID: "q-ok", Name: "worker", Input: `{}`},
			}},
			&provider.Finish{Reason: "tool_calls"},
		}, nil)}
	}}

	runtime := startStreamingToolRuntime(t, store, model, tools, gate, nil)
	execution := promptAndWait(t, store, runtime, session, "try tools")
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}
	if model.calls() != 2 {
		t.Errorf("provider calls = %d, want 2 (next step still runs)", model.calls())
	}
	if guardedRun.Load() != 0 || askerRun.Load() != 1 || workerRun.Load() != 1 || gate.count() != 3 {
		t.Errorf("run counts guarded/asker/worker = %d/%d/%d, gate = %d; want 0, 1, 1, 3",
			guardedRun.Load(), askerRun.Load(), workerRun.Load(), gate.count())
	}

	ctx := context.Background()
	exchanges, err := store.ToolExchanges(ctx, session.ID)
	if err != nil || len(exchanges) != 3 {
		t.Fatalf("exchanges = %+v, %v; want 3", exchanges, err)
	}
	wantTypes := []string{"permission_rejected", "question_dismissed"}
	for i := 0; i < 2; i++ {
		ex := exchanges[i]
		if ex.Status != "error" || ex.Error == nil || ex.Error.Type != wantTypes[i] {
			t.Errorf("exchange %d = status %s error %+v, want %s", i, ex.Status, ex.Error, wantTypes[i])
		}
	}
	if exchanges[2].Status != "completed" || exchanges[2].ProviderCallID != "q-ok" {
		t.Errorf("third exchange = %+v, want completed q-ok", exchanges[2])
	}

	summary := summarizeToolEvents(t, allEvents(t, store, session.ID))
	for _, ex := range exchanges {
		if len(summary.terminals[ex.ToolCallID]) != 1 {
			t.Errorf("call %s terminals = %d, want exactly 1", ex.ToolCallID, len(summary.terminals[ex.ToolCallID]))
		}
	}

	_, results := assistantToolExchangeMessages(t, model.request(1))
	wantResults := []struct{ id, text string }{
		{"q-rej", "user declined"},
		{"q-ask", "question dismissed"},
		{"q-ok", "worker ok"},
	}
	if len(results) != len(wantResults) {
		t.Fatalf("tool result messages = %d, want %d", len(results), len(wantResults))
	}
	for i, want := range wantResults {
		if results[i].ToolCallID != want.id || results[i].Text != want.text {
			t.Errorf("result %d = (%s, %q), want (%s, %q)", i, results[i].ToolCallID, results[i].Text, want.id, want.text)
		}
	}
}

// Invariant: a panic inside a tool goroutine cannot crash the server or leave
// an open call; it settles its own call and the turn ends failed after all
// siblings have settled.
func TestToolPanicStillWritesOneTerminalFact(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.ToolCalls{Calls: []provider.ToolCall{
				{ID: "panics", Name: "panicker", Input: `{}`},
				{ID: "fine", Name: "fine_tool", Input: `{}`},
			}},
			&provider.Finish{Reason: "tool_calls"},
		}, nil)}
	}}
	panicker := &planTool{name: "panicker", prepare: func(json.RawMessage) (*tool.Plan, error) {
		return &tool.Plan{Run: func(context.Context) (*tool.Result, error) {
			panic("boom")
		}}, nil
	}}
	fine := &planTool{name: "fine_tool", prepare: func(json.RawMessage) (*tool.Plan, error) {
		return &tool.Plan{Run: func(context.Context) (*tool.Result, error) {
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "fine"}}}, nil
		}}, nil
	}}

	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{panicker, fine}, nil, nil)
	promptSession(t, store, runtime, session, "panic test")
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusFailed || execution.Code != "panic" {
		t.Fatalf("execution = %+v, want failed with code panic", execution)
	}
	open, err := store.OpenToolCalls(context.Background(), session.ID)
	if err != nil || len(open) != 0 {
		t.Fatalf("open calls = %+v, %v; want none", open, err)
	}
	summary := summarizeToolEvents(t, allEvents(t, store, session.ID))
	if len(summary.called) != 2 {
		t.Fatalf("called = %d, want 2", len(summary.called))
	}
	for _, called := range summary.called {
		terms := summary.terminals[called.ToolCallID]
		if len(terms) != 1 {
			t.Errorf("call %s terminals = %d, want 1", called.ToolCallID, len(terms))
			continue
		}
		if summary.endSeqs[1] == nil || terms[0] > summary.endSeqs[1][0] {
			t.Errorf("call %s terminal not before step.ended", called.ToolCallID)
		}
	}
}
