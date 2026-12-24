package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

type agentProgressTool struct {
	name      string
	schema    json.RawMessage
	runCustom func(ctx context.Context, env *tool.Env, input json.RawMessage) (*tool.Result, error)
}

func (t *agentProgressTool) Name() string { return t.name }
func (t *agentProgressTool) Description() string {
	return "agent progress test tool"
}
func (t *agentProgressTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (t *agentProgressTool) OutputSchema() json.RawMessage { return t.schema }
func (t *agentProgressTool) Prepare(input json.RawMessage, env *tool.Env) (*tool.Plan, error) {
	rawInput := append(json.RawMessage(nil), input...)
	return &tool.Plan{Checks: []permission.Check{{Action: "progress_test", Resource: "*"}},
		Run: func(ctx context.Context) (*tool.Result, error) {
			return t.runCustom(ctx, env, rawInput)
		}}, nil
}

func collectLiveSessionEvents(ctx context.Context, sub *state.Subscription) <-chan state.Event {
	ch := make(chan state.Event, 4096)
	go func() {
		defer close(ch)
		for {
			event, ok := sub.Recv(ctx)
			if !ok {
				return
			}
			select {
			case ch <- event:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch
}

func drainUntilEventType(t *testing.T, ctx context.Context, ch <-chan state.Event, eventType string) []state.Event {
	t.Helper()
	var events []state.Event
	deadline := time.After(20 * time.Second)
	for {
		select {
		case e, ok := <-ch:
			if !ok {
				t.Fatalf("live event stream closed before %s", eventType)
			}
			events = append(events, e)
			if e.Type == eventType {
				return events
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", eventType)
		case <-ctx.Done():
			t.Fatalf("context done waiting for %s: %v", eventType, ctx.Err())
		}
	}
}

// Invariant: concurrent calls in one step publish called -> progress* -> one
// terminal on live subscribers without cross-ID mixing, while the durable log
// holds called and terminal facts only and late progress never publishes.
func TestAgentPublishesOrderedTransientToolProgressWithoutPersisting(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, session := newCompactionSession(t)
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	live := collectLiveSessionEvents(ctx, sub)

	impl := &agentProgressTool{
		name:   "prog_tool",
		schema: json.RawMessage(`{"type":"object","required":["tag"],"properties":{"tag":{"type":"string"}}}`),
		runCustom: func(_ context.Context, env *tool.Env, input json.RawMessage) (*tool.Result, error) {
			var in struct {
				Tag string `json:"tag"`
			}
			_ = json.Unmarshal(input, &in)
			for i := 0; i < 6; i++ {
				// Deliberately pass forged IDs: the runtime must overwrite them.
				env.Progress(tool.ProgressUpdate{
					ToolCallID: "call_forged", Tool: "forged", MessageID: "msg_forged",
					Delta:    fmt.Sprintf("%s-%d", in.Tag, i),
					Metadata: map[string]any{"tag": in.Tag, "seq": i},
				})
			}
			env.Progress(tool.ProgressUpdate{
				Phase: "status", Metadata: map[string]any{"tag": in.Tag, "status": "running"},
			})
			return &tool.Result{
				Output: json.RawMessage(fmt.Sprintf(`{"tag":%q}`, in.Tag)),
			}, nil
		},
	}
	model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call == 0 {
			return &scriptedStream{next: eventSequence([]provider.Event{
				&provider.ToolCalls{Calls: []provider.ToolCall{
					{ID: "prov-a", Name: "prog_tool", Input: `{"tag":"a"}`},
					{ID: "prov-b", Name: "prog_tool", Input: `{"tag":"b"}`},
				}},
				&provider.Finish{Reason: "tool_calls"},
			}, nil)}
		}
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.TextDelta{Text: "done"},
			&provider.Finish{Reason: "stop"},
		}, nil)}
	}}
	// Checks non-empty: supply a gate that allows.
	gate := &recordingGate{}
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{impl}, gate, nil)
	promptSession(t, store, runtime, session, "run concurrent progress tools")

	events := drainUntilEventType(t, ctx, live, protocol.EventExecutionSucceeded)
	// Drain briefly past execution.succeeded for any stray late progress.
	quietDeadline := time.After(200 * time.Millisecond)
collectExtra:
	for {
		select {
		case e, ok := <-live:
			if !ok {
				break collectExtra
			}
			events = append(events, e)
		case <-quietDeadline:
			break collectExtra
		}
	}

	tagByCall := map[string]string{}
	progressByCall := map[string][]protocol.ToolProgressData{}
	progressLiveIndex := map[string][]int{}
	terminalIndex := map[string]int{}
	terminalCount := map[string]int{}
	calledIndex := map[string]int{}

	for idx, e := range events {
		switch e.Type {
		case protocol.EventToolCalled:
			var data protocol.ToolCalledData
			if err := json.Unmarshal(e.Data, &data); err != nil {
				t.Fatal(err)
			}
			var in struct {
				Tag string `json:"tag"`
			}
			_ = json.Unmarshal(data.Input, &in)
			tagByCall[data.ToolCallID] = in.Tag
			calledIndex[data.ToolCallID] = idx
		case protocol.EventToolProgress:
			if e.Seq != 0 {
				t.Errorf("progress event has durable Seq %d, want 0", e.Seq)
			}
			data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
			if err != nil {
				t.Fatalf("decode progress: %v", err)
			}
			p := data.(*protocol.ToolProgressData)
			progressByCall[p.ToolCallID] = append(progressByCall[p.ToolCallID], *p)
			progressLiveIndex[p.ToolCallID] = append(progressLiveIndex[p.ToolCallID], idx)
			if p.MessageID == "msg_forged" || p.Tool == "forged" || p.ToolCallID == "call_forged" {
				t.Errorf("forged identity leaked into live progress: %+v", p)
			}
			if p.MessageID == "" || p.Tool != "prog_tool" {
				t.Errorf("progress missing messageID/tool: %+v", p)
			}
		case protocol.EventToolSuccess, protocol.EventToolFailed:
			var probe struct {
				ToolCallID string `json:"toolCallID"`
			}
			_ = json.Unmarshal(e.Data, &probe)
			if probe.ToolCallID != "" {
				terminalCount[probe.ToolCallID]++
				terminalIndex[probe.ToolCallID] = idx
			}
		}
	}

	if len(tagByCall) != 2 || len(progressByCall) != 2 {
		t.Fatalf("calls=%d progressCallIDs=%d, want 2 each", len(tagByCall), len(progressByCall))
	}
	for callID, tag := range tagByCall {
		updates := progressByCall[callID]
		if len(updates) != 7 {
			t.Errorf("call %s progress count = %d, want 7", callID, len(updates))
		}
		for _, p := range updates {
			if got := progressMetadataTag(p); got != "" && got != tag {
				t.Errorf("progress on %s has tag %q, want %q", callID, got, tag)
			}
		}
		indices := progressLiveIndex[callID]
		if len(indices) > 0 && (indices[0] <= calledIndex[callID] || indices[len(indices)-1] >= terminalIndex[callID]) {
			t.Errorf("call %s progress outside (called, terminal): called=%d first=%d last=%d term=%d",
				callID, calledIndex[callID], indices[0], indices[len(indices)-1], terminalIndex[callID])
		}
		if terminalCount[callID] != 1 {
			t.Errorf("call %s terminal count = %d, want exactly 1", callID, terminalCount[callID])
		}
	}

	// Structured Output without Content normalized to JSON text and validated.
	durable := allEvents(t, store, session.ID)
	progressInLog := 0
	successTexts := map[string]bool{}
	for _, e := range durable {
		if e.Type == protocol.EventToolProgress {
			progressInLog++
		}
		if e.Type == protocol.EventToolSuccess {
			var s protocol.ToolSuccessData
			if err := json.Unmarshal(e.Data, &s); err == nil && len(s.Content) == 1 {
				successTexts[s.Content[0].Text] = true
			}
		}
	}
	if !successTexts[`{"tag":"a"}`] || !successTexts[`{"tag":"b"}`] {
		t.Errorf("durable tool.success Content = %v, want normalized JSON text from Output", successTexts)
	}
	if progressInLog != 0 {
		t.Errorf("durable log contains %d session.tool.progress events, want 0", progressInLog)
	}
}

// progressMetadataTag extracts metadata.tag from raw Metadata JSON.
func progressMetadataTag(p protocol.ToolProgressData) string {
	var m map[string]any
	_ = json.Unmarshal(p.Metadata, &m)
	s, _ := m["tag"].(string)
	return s
}

// Invariant: cancelling a tool stops progress at cancellation, drops late
// calls from the cancelled Run and after Execute returns, and writes one
// aborted terminal with no leaked goroutines.
func TestAgentToolProgressStopsOnCancelWithoutGoroutineLeak(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, session := newCompactionSession(t)
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	live := collectLiveSessionEvents(ctx, sub)

	ready := make(chan struct{})
	lateDone := make(chan struct{})
	impl := &agentProgressTool{name: "block_prog"}
	impl.runCustom = func(ctx context.Context, env *tool.Env, _ json.RawMessage) (*tool.Result, error) {
		env.Progress(tool.ProgressUpdate{Delta: "before-cancel"})
		close(ready)
		<-ctx.Done()
		// Already cancelled: these 10 emissions must be dropped.
		for i := 0; i < 10; i++ {
			env.Progress(tool.ProgressUpdate{Delta: "after-cancel"})
		}
		// Keep emitting after Execute returns; all must be dropped and the
		// goroutine must exit promptly on its own.
		go func() {
			defer close(lateDone)
			time.Sleep(40 * time.Millisecond)
			for i := 0; i < 10; i++ {
				env.Progress(tool.ProgressUpdate{Delta: "late"})
			}
		}()
		return nil, ctx.Err()
	}
	model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call == 0 {
			return &scriptedStream{next: eventSequence([]provider.Event{
				&provider.ToolCalls{Calls: []provider.ToolCall{
					{ID: "prov-c", Name: "block_prog", Input: `{}`},
				}},
				&provider.Finish{Reason: "tool_calls"},
			}, nil)}
		}
		// Block the next model stream until cancelled so interrupt wins cleanly.
		return &scriptedStream{next: func(ctx context.Context, _ int) (provider.Event, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
	}}

	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{impl}, &recordingGate{}, nil)
	promptSession(t, store, runtime, session, "start blocking progress tool")

	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("tool Run never entered")
	}
	if !runtime.Interrupt(session.ID) {
		t.Fatal("Interrupt returned false for active execution")
	}

	// Drain live events for enough wall time to cover the late emitter.
	events := make([]state.Event, 0, 128)
	drainCtx, stopDrain := context.WithTimeout(ctx, 300*time.Millisecond)
	defer stopDrain()
collectLoop:
	for {
		select {
		case e, ok := <-live:
			if !ok {
				break collectLoop
			}
			events = append(events, e)
		case <-drainCtx.Done():
			break collectLoop
		}
	}

	select {
	case <-lateDone:
	default:
		t.Error("late-emitting goroutine did not exit (goroutine leak)")
	}

	progressSeen := 0
	terminalFailed := 0
	terminalIdx := -1
	lastProgressIdx := -1
	for i, e := range events {
		switch e.Type {
		case protocol.EventToolProgress:
			progressSeen++
			lastProgressIdx = i
			var p protocol.ToolProgressData
			if err := json.Unmarshal(e.Data, &p); err != nil {
				t.Fatal(err)
			}
			if p.Delta != "before-cancel" {
				t.Errorf("unexpected progress after cancellation: %+v", p)
			}
		case protocol.EventToolFailed:
			terminalFailed++
			terminalIdx = i
		}
	}
	if progressSeen != 1 {
		t.Errorf("progress events seen = %d, want only the 1 pre-cancel update", progressSeen)
	}
	if terminalFailed != 1 || terminalIdx <= lastProgressIdx {
		t.Errorf("failed terminals=%d terminalIdx=%d lastProgress=%d, want exactly one failed after progress",
			terminalFailed, terminalIdx, lastProgressIdx)
	}

	durable := allEvents(t, store, session.ID)
	failedFacts := 0
	for _, e := range durable {
		if e.Type == protocol.EventToolProgress {
			t.Error("durable log recorded session.tool.progress")
		}
		if e.Type == protocol.EventToolFailed {
			failedFacts++
		}
	}
	if failedFacts != 1 {
		t.Errorf("durable aborted tool.failed facts = %d, want 1", failedFacts)
	}
}

// Invariant: agent.StartSubagent fires OnStarted once with the admitted child
// session ID before StartSubagent returns for both foreground and background.
func TestStartSubagentInvokesOnStartedBeforeReturn(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, _, session := openStore(t)
	model2 := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.TextDelta{Text: "child reply"},
			&provider.Finish{Reason: "stop"},
		}, nil)}
	}}
	runtime := startStreamingToolRuntime(t, store, model2, nil, nil, nil)

	for _, bg := range []bool{false, true} {
		var mu sync.Mutex
		var startedIDs []string
		outcome, err := runtime.StartSubagent(ctx, tool.SubagentRequest{
			ParentSessionID: session.ID,
			Agent:           "general",
			Description:     "onstarted test",
			Prompt:          "work",
			Background:      bg,
			OnStarted: func(childID string) {
				mu.Lock()
				startedIDs = append(startedIDs, childID)
				mu.Unlock()
			},
		})
		if err != nil {
			t.Fatalf("StartSubagent(bg=%v): %v", bg, err)
		}
		mu.Lock()
		count := len(startedIDs)
		mu.Unlock()
		if count != 1 || startedIDs[0] != outcome.SessionID || outcome.SessionID == "" {
			t.Errorf("bg=%v OnStarted ids=%v, want once with outcome session %s", bg, startedIDs, outcome.SessionID)
		}
	}
}
