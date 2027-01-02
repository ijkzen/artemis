package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// safetyTestTool pairs a test Plan body with explicit SafetyProvider metadata.
type safetyTestTool struct {
	name   string
	safety tool.SafetyInfo
	body   func(input json.RawMessage) (func(ctx context.Context) (*tool.Result, error), error)
}

func (s *safetyTestTool) Name() string                 { return s.name }
func (s *safetyTestTool) Description() string          { return "safety test " + s.name }
func (s *safetyTestTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (s *safetyTestTool) ToolSafety() tool.SafetyInfo  { return s.safety }
func (s *safetyTestTool) Prepare(input json.RawMessage, _ *tool.Env) (*tool.Plan, error) {
	run, err := s.body(input)
	if err != nil {
		return nil, err
	}
	return &tool.Plan{Run: run}, nil
}

func tsGateChan(t *testing.T) (chan struct{}, func()) {
	t.Helper()
	ch := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(open)
	return ch, open
}

func tsWaitTrue(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func assertNoSignalWithin[T any](t *testing.T, ch <-chan T, d time.Duration, msg string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("%s (unexpected value %v)", msg, v)
	case <-time.After(d):
	}
}

// Invariant: parallel-safe calls group up to ToolMaxConcurrency (5) into
// sequential WHOLE-GROUP waves (group w+1 never starts while even ONE body of
// group w is still running — stronger than a semaphore), across multiple
// ToolCalls events in one stream, never exceeding maxConcurrency, and model
// results remain in exact provider order.
func TestToolSchedulingGroupCapWavesAndProviderOrder(t *testing.T) {
	t.Parallel()

	par := tool.SafetyInfo{ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeNone}
	var active, maxPeak atomic.Int32
	entered := make(chan int, 64)
	tokens := make(chan struct{}, 64)
	t.Cleanup(func() { close(tokens) })
	// On clean pass tokens are only sent by this goroutine (never after return),
	// and close(tokens) on cleanup also unblocks any stuck worker on failure.

	waveTool := &safetyTestTool{name: "pwave", safety: par, body: func(input json.RawMessage) (func(context.Context) (*tool.Result, error), error) {
		var in struct {
			Idx int `json:"idx"`
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		idx := in.Idx
		return func(ctx context.Context) (*tool.Result, error) {
			cur := active.Add(1)
			for {
				old := maxPeak.Load()
				if cur <= old || maxPeak.CompareAndSwap(old, cur) {
					break
				}
			}
			entered <- idx
			select {
			case <-tokens:
			case <-ctx.Done():
				active.Add(-1)
				return nil, ctx.Err()
			}
			active.Add(-1)
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: fmt.Sprintf("result-%d", idx)}}}, nil
		}, nil
	}}

	model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call == 0 {
			var c1, c2 []provider.ToolCall
			for i := 0; i < 20; i++ {
				tc := provider.ToolCall{ID: fmt.Sprintf("prov-%d", i), Name: "pwave", Input: fmt.Sprintf(`{"idx":%d}`, i)}
				if i < 9 {
					c1 = append(c1, tc)
				} else {
					c2 = append(c2, tc)
				}
			}
			return &scriptedStream{next: eventSequence([]provider.Event{
				&provider.ToolCalls{Calls: c1},
				&provider.ToolCalls{Calls: c2},
				&provider.Finish{Reason: "tool_calls"},
			}, nil)}
		}
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.TextDelta{Text: "all 20 done"},
			&provider.Finish{Reason: "stop"},
		}, nil)}
	}}

	store, session := newCompactionSession(t)
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{waveTool}, nil, func(o *agent.Options) {
		o.ToolMaxConcurrency = 5
	})
	promptSession(t, store, runtime, session, "run 20 parallel units")

	collectExact := func(w int, startIdx int) {
		seen := make(map[int]bool)
		for len(seen) < 5 {
			select {
			case idx := <-entered:
				if idx < startIdx || idx >= startIdx+5 || seen[idx] {
					t.Fatalf("wave %d got unexpected/duplicate idx %d (want unique in [%d,%d))", w, idx, startIdx, startIdx+5)
				}
				seen[idx] = true
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out collecting wave %d (got %d/5)", w, len(seen))
			}
		}
	}

	// Wave 0 = indices 0..4.
	collectExact(0, 0)
	if got := active.Load(); got != 5 || maxPeak.Load() != 5 {
		t.Fatalf("wave 0 active=%d maxPeak=%d, want 5/5", got, maxPeak.Load())
	}
	// Release only 4 of 5 -> 1 group-0 member still running -> wave 1 must NOT start.
	for i := 0; i < 4; i++ {
		tokens <- struct{}{}
	}
	tsWaitTrue(t, 3*time.Second, "4 of wave 0 exited leaving 1 running", func() bool { return active.Load() == 1 })
	assertNoSignalWithin(t, entered, 40*time.Millisecond,
		"wave 1 started while 1 group-0 member still running (semaphore leak instead of group barrier)")

	// Release last group-0 member -> wave 1 starts and completes in order.
	tokens <- struct{}{}
	collectExact(1, 5)
	for i := 0; i < 5; i++ {
		tokens <- struct{}{}
	}
	collectExact(2, 10)
	for i := 0; i < 5; i++ {
		tokens <- struct{}{}
	}
	collectExact(3, 15)
	for i := 0; i < 5; i++ {
		tokens <- struct{}{}
	}

	ex := waitTerminalExecution(t, store, session.ID)
	if ex.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v (%s), want succeeded", ex, ex.Message)
	}
	if maxPeak.Load() != 5 {
		t.Errorf("maxPeak concurrent bodies = %d, want exactly 5", maxPeak.Load())
	}
	callIDs, results := assistantToolExchangeMessages(t, model.request(1))
	if len(callIDs) != 20 || len(results) != 20 {
		t.Fatalf("callIDs/results len = %d/%d, want 20/20", len(callIDs), len(results))
	}
	for i := 0; i < 20; i++ {
		wantID := fmt.Sprintf("prov-%d", i)
		wantText := fmt.Sprintf("result-%d", i)
		if callIDs[i] != wantID || results[i].ToolCallID != wantID || results[i].Text != wantText {
			t.Errorf("position %d = (%s, %s, %q), want (%s, %s, %q)",
				i, callIDs[i], results[i].ToolCallID, results[i].Text, wantID, wantID, wantText)
		}
	}
}

// decodeToolSuccessByProviderID finds a tool.success content string for the
// given model providerCallID in the session durable log.
func decodeToolSuccessByProviderID(t *testing.T, store *state.Store, sessionID, providerCallID string) (string, bool) {
	t.Helper()
	events := allEvents(t, store, sessionID)
	var internalID string
	for _, ev := range events {
		if ev.Type != protocol.EventToolCalled {
			continue
		}
		dec, err := protocol.DecodeEventData(ev.Type, ev.Version, ev.Data)
		if err != nil {
			continue
		}
		cd := dec.(*protocol.ToolCalledData)
		if cd.ProviderCallID == providerCallID {
			internalID = cd.ToolCallID
		}
	}
	if internalID == "" {
		return "", false
	}
	for _, ev := range events {
		if ev.Type != protocol.EventToolSuccess {
			continue
		}
		dec, err := protocol.DecodeEventData(ev.Type, ev.Version, ev.Data)
		if err != nil {
			continue
		}
		sd := dec.(*protocol.ToolSuccessData)
		if sd.ToolCallID != internalID {
			continue
		}
		var b strings.Builder
		for _, part := range sd.Content {
			b.WriteString(part.Text)
		}
		return b.String(), true
	}
	return "", false
}

type trialScriptProvider struct {
	mu     sync.Mutex
	bySess map[string][]provider.Event
	calls  map[string]int
}

func (p *trialScriptProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	scope, _ := provider.HTTPHookScopeFromContext(ctx)
	p.mu.Lock()
	if p.calls == nil {
		p.calls = make(map[string]int)
	}
	c := p.calls[scope.SessionID]
	p.calls[scope.SessionID] = c + 1
	evs := p.bySess[scope.SessionID]
	p.mu.Unlock()
	if len(evs) == 0 {
		return &scriptedStream{next: eventSequence(nil, nil)}, nil
	}
	if c > 0 {
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.TextDelta{Text: "trial-finished"},
			&provider.Finish{Reason: "stop"},
		}, nil)}, nil
	}
	return &scriptedStream{next: eventSequence(evs, nil)}, nil
}

func (p *trialScriptProvider) setScript(sessionID string, toolCalls []provider.ToolCall) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.bySess == nil {
		p.bySess = make(map[string][]provider.Event)
	}
	p.bySess[sessionID] = []provider.Event{
		&provider.ToolCalls{Calls: toolCalls},
		&provider.Finish{Reason: "tool_calls"},
	}
}

// Invariant (real built-in tools): write(x)->read(x) in one batch never reads a
// stale pre-write version (0/10 stale on `on`); read BEFORE write preserves causal
// order (read sees OLD before write in 10/10, zero order inversion, file then NEW).
// Each trial uses its own fresh session so executions never drain-mix turns.
func TestToolSchedulingBuiltInWriteReadCausalOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Case 1: write -> read on `on` (default ToolMaxConcurrency 0 -> 10).
	{
		store, err := state.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.Close() }()
		ws, err := store.RegisterWorkspace(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		prov := &trialScriptProvider{}
		rt := startStreamingToolRuntime(t, store, prov, nil, nil, nil)

		stale := 0
		for trial := 1; trial <= 10; trial++ {
			if err := os.WriteFile(ws.Root+"/x.txt", []byte("OLD"), 0o600); err != nil {
				t.Fatal(err)
			}
			sess, err := store.CreateSession(ctx, ws.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			prov.setScript(sess.ID, []provider.ToolCall{
				{ID: "prov-write", Name: "write", Input: fmt.Sprintf(`{"path":"x.txt","content":"NEW-%d"}`, trial)},
				{ID: "prov-read", Name: "read", Input: `{"path":"x.txt"}`},
			})
			promptSession(t, store, rt, sess, "trial")
			ex := waitTerminalExecution(t, store, sess.ID)
			if ex.Status != protocol.ExecutionStatusSucceeded {
				t.Fatalf("trial %d status %v (%s)", trial, ex.Status, ex.Message)
			}
			body, ok := decodeToolSuccessByProviderID(t, store, sess.ID, "prov-read")
			if !ok || !strings.Contains(body, fmt.Sprintf("NEW-%d", trial)) {
				stale++
				t.Logf("write->read trial %d stale body: ok=%v %q", trial, ok, body)
			}
		}
		if stale != 0 {
			t.Fatalf("write->read stale verification reads = %d/10, want 0 (barrier ordering failed)", stale)
		}
	}

	// Case 2: read BEFORE write in provider order -> read must see OLD (0 order inversions).
	{
		store, err := state.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.Close() }()
		ws, err := store.RegisterWorkspace(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		prov := &trialScriptProvider{}
		rt := startStreamingToolRuntime(t, store, prov, nil, nil, nil)

		inverted := 0
		for trial := 1; trial <= 10; trial++ {
			if err := os.WriteFile(ws.Root+"/x.txt", []byte("OLD"), 0o600); err != nil {
				t.Fatal(err)
			}
			sess, err := store.CreateSession(ctx, ws.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			prov.setScript(sess.ID, []provider.ToolCall{
				{ID: "prov-read", Name: "read", Input: `{"path":"x.txt"}`},
				{ID: "prov-write", Name: "write", Input: fmt.Sprintf(`{"path":"x.txt","content":"NEW-%d"}`, trial)},
			})
			promptSession(t, store, rt, sess, "trial")
			ex := waitTerminalExecution(t, store, sess.ID)
			if ex.Status != protocol.ExecutionStatusSucceeded {
				t.Fatalf("trial %d status %v (%s)", trial, ex.Status, ex.Message)
			}
			body, ok := decodeToolSuccessByProviderID(t, store, sess.ID, "prov-read")
			if !ok || !strings.Contains(body, "OLD") {
				inverted++
				t.Logf("read->write order inversion at trial %d: ok=%v body=%q", trial, ok, body)
			}
			disk, _ := os.ReadFile(ws.Root + "/x.txt")
			if string(disk) != fmt.Sprintf("NEW-%d", trial) {
				t.Fatalf("after turn %d disk content = %q, want NEW-%d (write must complete)", trial, string(disk), trial)
			}
		}
		if inverted != 0 {
			t.Fatalf("read-before-write order inversions = %d/10, want 0", inverted)
		}
	}
}

// Invariant (real built-in edit + shell): edit(x) then shell(cat x) always lets
// shell verification see the post-edit content (0 stale shell reads); shell(x)
// BEFORE edit in provider order always reads pre-edit content.
func TestToolSchedulingBuiltInEditShellBarrier(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, reverse := range []bool{false, true} {
		name := "edit-then-shell"
		if reverse {
			name = "shell-before-edit"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, err := state.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			ws, err := store.RegisterWorkspace(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			prov := &trialScriptProvider{}
			rt := startStreamingToolRuntime(t, store, prov, nil, nil, nil)

			for trial := 1; trial <= 10; trial++ {
				if err := os.WriteFile(ws.Root+"/e.txt", []byte("OLD-MARK\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				sess, err := store.CreateSession(ctx, ws.ID, "")
				if err != nil {
					t.Fatal(err)
				}
				editCall := provider.ToolCall{
					ID: "prov-edit", Name: "edit",
					Input: `{"path":"e.txt","oldString":"OLD-MARK","newString":"NEW-MARK"}`,
				}
				shCall := provider.ToolCall{
					ID: "prov-shell", Name: "bash",
					Input: `{"command":"cat e.txt"}`,
				}
				batch := []provider.ToolCall{editCall, shCall}
				if reverse {
					batch = []provider.ToolCall{shCall, editCall}
				}
				prov.setScript(sess.ID, batch)
				promptSession(t, store, rt, sess, "trial")
				ex := waitTerminalExecution(t, store, sess.ID)
				if ex.Status != protocol.ExecutionStatusSucceeded {
					t.Fatalf("trial %d failed: %+v", trial, ex)
				}
				shOut, ok := decodeToolSuccessByProviderID(t, store, sess.ID, "prov-shell")
				if !ok {
					t.Fatalf("trial %d shell success missing", trial)
				}
				if !reverse && !strings.Contains(shOut, "NEW-MARK") {
					t.Fatalf("edit->shell stale verification at trial %d: shell saw %q (want NEW-MARK)", trial, shOut)
				}
				if reverse && !strings.Contains(shOut, "OLD-MARK") {
					t.Fatalf("shell-before-edit trial %d shell did not read OLD content: saw %q", trial, shOut)
				}
			}
		})
	}
}

type intervalRecord struct {
	key        string
	start, end time.Time // monotonic clock preserved (UnixNano strips it and Windows wall time jumps)
}

func intervalsOverlap(a, b intervalRecord) bool {
	return a.start.Before(b.end) && b.start.Before(a.end)
}

func findInterval(recs []intervalRecord, key string) intervalRecord {
	for _, r := range recs {
		if r.key == key {
			return r
		}
	}
	return intervalRecord{}
}

// Invariant: safe parallel calls in the same group overlap in wall-clock Run
// intervals while any pair separated by a barrier group has ZERO interval
// overlap; an execute.before hook conservatively turns parallel calls into
// serial barriers (hook rename guard).
// toolGateRun holds handles for one gate-driven tool run so the main test
// goroutine can prove simultaneous in-flight execution and barrier non-overlap
// without fixed-duration overlap sleeps.
type toolGateRun struct {
	store     *state.Store
	sessionID string
	mu        *sync.Mutex
	recs      []intervalRecord
	activeAll *atomic.Int64
	maxAll    *atomic.Int64
	maxPar0   *atomic.Int64
	maxPar2   *atomic.Int64
	parSawM   *atomic.Int64
	parSawC   *atomic.Int64
	parSawD   *atomic.Int64
	entered   chan string
	openKey   func(string)
}

func (r *toolGateRun) snapshotRecs() []intervalRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]intervalRecord(nil), r.recs...)
}

// Invariant: safe parallel calls in the same group overlap in Run while any pair
// separated by a barrier group has ZERO overlap; an execute.before hook turns
// parallel calls into serial barriers. Parallel overlap is proven by parking
// both members inside Run on closed release gates and observing both entry
// signals before opening them (pigeonhole: both Run bodies are active at once).
// Cross-group non-overlap is proven both by atomic in-flight counters observed
// at entry and by interval non-overlap. Hook serialization is proven by holding
// the first call parked while checking no second call enters, then releasing
// and asserting lifetime max concurrent Run count == 1.
func TestToolSchedulingIntervalBarriersParallelOverlapAndHookGuard(t *testing.T) {
	t.Parallel()

	par := tool.SafetyInfo{ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeNone}
	bar := tool.SafetyInfo{ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeWorkspace}

	newGatedRun := func(spec [][2]string, hooks *hook.Registry, gateKeys []string) *toolGateRun {
		h := &toolGateRun{
			mu:        &sync.Mutex{},
			activeAll: &atomic.Int64{},
			maxAll:    &atomic.Int64{},
			maxPar0:   &atomic.Int64{},
			maxPar2:   &atomic.Int64{},
			parSawM:   &atomic.Int64{},
			parSawC:   &atomic.Int64{},
			parSawD:   &atomic.Int64{},
			entered:   make(chan string, 32),
		}
		releaseCh := make(map[string]chan struct{}, len(gateKeys))
		onceMap := make(map[string]*sync.Once, len(gateKeys))
		for _, k := range gateKeys {
			releaseCh[k] = make(chan struct{})
			onceMap[k] = &sync.Once{}
		}
		h.openKey = func(k string) {
			once, ok := onceMap[k]
			if !ok {
				return
			}
			once.Do(func() { close(releaseCh[k]) })
		}

		var parLive, barLive atomic.Int64
		mk := func(name string, s tool.SafetyInfo) tool.Tool {
			isPar := name == "pread"
			return &safetyTestTool{name: name, safety: s, body: func(input json.RawMessage) (func(context.Context) (*tool.Result, error), error) {
				var in struct {
					K string `json:"k"`
				}
				_ = json.Unmarshal(input, &in)
				return func(ctx context.Context) (*tool.Result, error) {
					if isPar {
						live := parLive.Add(1)
						bumpMax := func(m *atomic.Int64) {
							for prev := m.Load(); live > prev; prev = m.Load() {
								if m.CompareAndSwap(prev, live) {
									break
								}
							}
						}
						switch in.K {
						case "A", "B":
							bumpMax(h.maxPar0)
						case "C", "D":
							bumpMax(h.maxPar2)
						}
						switch in.K {
						case "C":
							h.parSawC.Store(barLive.Load())
						case "D":
							h.parSawD.Store(barLive.Load())
						}
					} else {
						h.parSawM.Store(parLive.Load())
						barLive.Add(1)
					}
					cur := h.activeAll.Add(1)
					for {
						prev := h.maxAll.Load()
						if cur <= prev || h.maxAll.CompareAndSwap(prev, cur) {
							break
						}
					}
					start := time.Now()
					h.entered <- in.K // buffered cap 32 > calls per run: never blocks
					if ch := releaseCh[in.K]; ch != nil {
						select {
						case <-ch:
						case <-ctx.Done():
						}
					}
					end := time.Now()
					h.mu.Lock()
					h.recs = append(h.recs, intervalRecord{key: in.K, start: start, end: end})
					h.mu.Unlock()
					h.activeAll.Add(-1)
					if isPar {
						parLive.Add(-1)
					} else {
						barLive.Add(-1)
					}
					return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: in.K}}}, nil
				}, nil
			}}
		}
		tools := []tool.Tool{mk("pread", par), mk("pmut", bar)}

		calls := make([]provider.ToolCall, 0, len(spec))
		for i, sp := range spec {
			calls = append(calls, provider.ToolCall{
				ID: fmt.Sprintf("c%d", i), Name: sp[0], Input: fmt.Sprintf(`{"k":%q}`, sp[1]),
			})
		}
		model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
			if call == 0 {
				return &scriptedStream{next: eventSequence([]provider.Event{
					&provider.ToolCalls{Calls: calls},
					&provider.Finish{Reason: "tool_calls"},
				}, nil)}
			}
			return &scriptedStream{next: eventSequence([]provider.Event{
				&provider.TextDelta{Text: "done"},
				&provider.Finish{Reason: "stop"},
			}, nil)}
		}}
		store, session := newCompactionSession(t)
		rt := startStreamingToolRuntime(t, store, model, tools, nil, func(o *agent.Options) {
			o.ToolMaxConcurrency = 4
			o.Hooks = hooks
		})
		h.store = store
		h.sessionID = session.ID
		// Registered after startStreamingToolRuntime so LIFO cleanup opens all
		// remaining gates before waiting for runtime shutdown.
		t.Cleanup(func() {
			for k := range releaseCh {
				h.openKey(k)
			}
		})
		promptSession(t, store, rt, session, "go")
		return h
	}

	collectUntil := func(entered <-chan string, wantKeys []string, timeout time.Duration, phase string) {
		want := make(map[string]bool, len(wantKeys))
		for _, k := range wantKeys {
			want[k] = true
		}
		deadline := time.Now().Add(timeout)
		for len(want) > 0 {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				t.Fatalf("timed out in %s waiting for entries %v", phase, want)
			}
			timer := time.NewTimer(remaining)
			select {
			case k := <-entered:
				timer.Stop()
				delete(want, k)
			case <-timer.C:
				t.Fatalf("timed out in %s waiting for entries %v", phase, want)
			}
		}
	}

	spec := [][2]string{
		{"pread", "A"}, {"pread", "B"},
		{"pmut", "M"},
		{"pread", "C"}, {"pread", "D"},
	}
	g := newGatedRun(spec, nil, []string{"A", "B", "C", "D"})
	collectUntil(g.entered, []string{"A", "B"}, 10*time.Second, "group0 entry")
	if g.activeAll.Load() < 2 {
		t.Fatalf("group 0 A and B both parked inside Run yet activeAll = %d, want >= 2", g.activeAll.Load())
	}
	g.openKey("A")
	g.openKey("B")

	collectUntil(g.entered, []string{"C", "D"}, 10*time.Second, "group2 entry")
	g.openKey("C")
	g.openKey("D")

	ex := waitTerminalExecution(t, g.store, g.sessionID)
	if ex.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("main execution failed: %+v", ex)
	}
	recs := g.snapshotRecs()
	if len(recs) != 5 {
		t.Fatalf("interval records = %d, want 5", len(recs))
	}
	// Positive overlap is proven by concurrent-in-Run peak counters, NOT wall
	// timestamps: Go's monotonic clock on Windows reads KUSER_SHARED_DATA
	// InterruptTime, which advances only on timer ticks, so startB and endA a
	// few microseconds apart can share one tick and fail strict Before.
	if g.maxPar0.Load() != 2 {
		t.Errorf("parallel group 0 peak in Run = %d, want 2 (A and B overlapped)", g.maxPar0.Load())
	}
	if g.maxPar2.Load() != 2 {
		t.Errorf("parallel group 2 peak in Run = %d, want 2 (C and D overlapped)", g.maxPar2.Load())
	}
	crossPairs := [][2]string{{"A", "M"}, {"B", "M"}, {"A", "C"}, {"B", "D"}, {"M", "C"}, {"M", "D"}, {"A", "D"}, {"B", "C"}}
	crossCount := 0
	for _, p := range crossPairs {
		if intervalsOverlap(findInterval(recs, p[0]), findInterval(recs, p[1])) {
			crossCount++
		}
	}
	if crossCount != 0 {
		t.Errorf("dangerous cross-group interval overlaps = %d, want 0", crossCount)
	}
	// Independent counter-based cross-check: barrier M started with 0 parallel
	// calls in Run, and C/D each started with 0 barrier calls in Run.
	if g.parSawM.Load() != 0 {
		t.Errorf("barrier M entered while %d parallel calls still in Run", g.parSawM.Load())
	}
	if g.parSawC.Load() != 0 || g.parSawD.Load() != 0 {
		t.Errorf("parallel C/D entered while barrier M in Run: parSawC=%d parSawD=%d", g.parSawC.Load(), g.parSawD.Load())
	}

	// A/B with execute.before hook: two parallel-tagged tools must serialize.
	par2Spec := [][2]string{{"pread", "A"}, {"pread", "B"}}
	gCtrl := newGatedRun(par2Spec, nil, []string{"A", "B"})
	collectUntil(gCtrl.entered, []string{"A", "B"}, 10*time.Second, "control entry")
	gCtrl.openKey("A")
	gCtrl.openKey("B")
	if ctrlEx := waitTerminalExecution(t, gCtrl.store, gCtrl.sessionID); ctrlEx.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("control execution failed: %+v", ctrlEx)
	}
	ctrlRecs := gCtrl.snapshotRecs()
	if len(ctrlRecs) != 2 || gCtrl.maxAll.Load() < 2 {
		t.Fatalf("control without hook: two parallel tools should overlap (records=%d maxInRun=%d)", len(ctrlRecs), gCtrl.maxAll.Load())
	}

	hookReg := hook.NewRegistry()
	hookReg.OnToolExecuteBefore(func(*hook.ToolExecuteBefore) error { return nil })
	gHook := newGatedRun(par2Spec, hookReg, []string{"A", "B"})

	// First call enters and parks on its closed gate. Identify which key came
	// first and prove the second does NOT enter during a bounded window while
	// the first is still held inside Run.
	var firstKey string
	select {
	case firstKey = <-gHook.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("hook run: first tool never entered Run")
	}
	secondKey := "B"
	if firstKey == "B" {
		secondKey = "A"
	}
	if got := gHook.activeAll.Load(); got != 1 {
		t.Fatalf("hook run: activeAll at first entry hold = %d, want 1", got)
	}
	select {
	case k := <-gHook.entered:
		t.Fatalf("hook run: second parallel call %s entered while hook-serialized %s still held in Run", k, firstKey)
	case <-time.After(150 * time.Millisecond):
	}
	gHook.openKey(firstKey)
	collectUntil(gHook.entered, []string{secondKey}, 10*time.Second, "hook second entry after first released")
	gHook.openKey(secondKey)

	if hookEx := waitTerminalExecution(t, gHook.store, gHook.sessionID); hookEx.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("hook execution failed: %+v", hookEx)
	}
	hookRecs := gHook.snapshotRecs()
	if len(hookRecs) != 2 {
		t.Fatalf("hook run interval records = %d, want 2", len(hookRecs))
	}
	if intervalsOverlap(findInterval(hookRecs, "A"), findInterval(hookRecs, "B")) {
		t.Error("with execute.before hook: parallel-tagged tools overlapped (hook rename guard inactive)")
	}
	if gHook.maxAll.Load() != 1 {
		t.Errorf("with execute.before hook: max simultaneous Run calls = %d, want exactly 1", gHook.maxAll.Load())
	}
}

// Invariant (streaming cross-ToolCalls-event barriers while stream is still
// open): incremental groups across separate ToolCalls events respect barriers
// in BOTH directions BEFORE stream Finish — a barrier group started after an
// in-flight parallel group waits for that group to finish, and subsequent
// parallel tools in a later stream event never start while the barrier tool
// is still running. Streaming parallel start before Finish is preserved.
func TestToolSchedulingStreamingCrossEventIncrementalBarrier(t *testing.T) {
	t.Parallel()

	par := tool.SafetyInfo{ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeNone}
	bar := tool.SafetyInfo{ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeWorkspace}

	releaseR, openR := tsGateChan(t)
	releaseB, openB := tsGateChan(t)
	releaseR3, openR3 := tsGateChan(t)
	gates := map[string]<-chan struct{}{
		"R1": releaseR, "R2": releaseR, "B": releaseB, "R3": releaseR3,
	}
	sendEv1 := make(chan struct{}, 1)
	sendEv2 := make(chan struct{}, 1)
	startedCh := make(chan string, 16)

	preadTool := &safetyTestTool{name: "pread", safety: par, body: func(input json.RawMessage) (func(context.Context) (*tool.Result, error), error) {
		var in struct {
			K string `json:"k"`
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return func(ctx context.Context) (*tool.Result, error) {
			startedCh <- in.K
			select {
			case <-gates[in.K]:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "res-" + in.K}}}, nil
		}, nil
	}}
	bmutTool := &safetyTestTool{name: "bmut", safety: bar, body: func(input json.RawMessage) (func(context.Context) (*tool.Result, error), error) {
		var in struct {
			K string `json:"k"`
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return func(ctx context.Context) (*tool.Result, error) {
			startedCh <- in.K
			select {
			case <-gates[in.K]:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "res-" + in.K}}}, nil
		}, nil
	}}

	model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call == 0 {
			return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
				switch index {
				case 0:
					return &provider.ToolCalls{Calls: []provider.ToolCall{
						{ID: "prov-1", Name: "pread", Input: `{"k":"R1"}`},
						{ID: "prov-2", Name: "pread", Input: `{"k":"R2"}`},
					}}, nil
				case 1:
					select {
					case <-sendEv1:
						return &provider.ToolCalls{Calls: []provider.ToolCall{
							{ID: "prov-3", Name: "bmut", Input: `{"k":"B"}`},
						}}, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				case 2:
					select {
					case <-sendEv2:
						return &provider.ToolCalls{Calls: []provider.ToolCall{
							{ID: "prov-4", Name: "pread", Input: `{"k":"R3"}`},
						}}, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				case 3:
					return &provider.Finish{Reason: "tool_calls"}, nil
				default:
					return nil, io.EOF
				}
			}}
		}
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.TextDelta{Text: "all-stream-tools-done"},
			&provider.Finish{Reason: "stop"},
		}, nil)}
	}}

	store, session := newCompactionSession(t)
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()

	rt := startStreamingToolRuntime(t, store, model, []tool.Tool{preadTool, bmutTool}, nil, func(o *agent.Options) {
		o.ToolMaxConcurrency = 10
	})
	promptSession(t, store, rt, session, "streaming barrier chain")

	waitStartedKey := func(want string) {
		t.Helper()
		select {
		case got := <-startedCh:
			if got != want {
				t.Fatalf("started key = %q, want %q", got, want)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("timed out waiting for started key %q", want)
		}
	}
	assertNoStartedWithin := func(d time.Duration, msg string) {
		t.Helper()
		select {
		case got := <-startedCh:
			t.Fatalf("%s (unexpected started key %q)", msg, got)
		case <-time.After(d):
		}
	}

	// 1. Parallel group G0 starts BEFORE stream Finish (streaming overlap preserved).
	seenFirst := map[string]bool{}
	for len(seenFirst) < 2 {
		select {
		case k := <-startedCh:
			if k != "R1" && k != "R2" {
				t.Fatalf("unexpected first-wave key %q", k)
			}
			seenFirst[k] = true
		case <-time.After(20 * time.Second):
			t.Fatalf("parallel tools did not both start before Finish: %v", seenFirst)
		}
	}

	// 2. Emit second ToolCalls event [B barrier] while R1/R2 held open.
	sendEv1 <- struct{}{}
	_ = receiveEvent(t, sub, func(ev state.Event) bool {
		if ev.Type != protocol.EventToolCalled {
			return false
		}
		d, err := protocol.DecodeEventData(ev.Type, ev.Version, ev.Data)
		return err == nil && d.(*protocol.ToolCalledData).ProviderCallID == "prov-3"
	})
	assertNoStartedWithin(40*time.Millisecond, "barrier B started while group 0 R1/R2 still running")

	// 3. Release group 0 -> B starts next (exact order).
	openR()
	waitStartedKey("B")

	// 4. Emit third ToolCalls event [R3 parallel] while B barrier held open.
	sendEv2 <- struct{}{}
	_ = receiveEvent(t, sub, func(ev state.Event) bool {
		if ev.Type != protocol.EventToolCalled {
			return false
		}
		d, err := protocol.DecodeEventData(ev.Type, ev.Version, ev.Data)
		return err == nil && d.(*protocol.ToolCalledData).ProviderCallID == "prov-4"
	})
	assertNoStartedWithin(40*time.Millisecond, "parallel R3 started while barrier B still running")

	openB()
	waitStartedKey("R3")
	openR3()

	ex := waitTerminalExecution(t, store, session.ID)
	if ex.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v (%s), want succeeded", ex, ex.Message)
	}
	callIDs, results := assistantToolExchangeMessages(t, model.request(1))
	wantIDs := []string{"prov-1", "prov-2", "prov-3", "prov-4"}
	wantTexts := []string{"res-R1", "res-R2", "res-B", "res-R3"}
	if len(callIDs) != 4 || len(results) != 4 {
		t.Fatalf("callIDs/results len = %d/%d, want 4/4", len(callIDs), len(results))
	}
	for i := 0; i < 4; i++ {
		if callIDs[i] != wantIDs[i] || results[i].Text != wantTexts[i] {
			t.Errorf("pos %d = (%s, %q), want (%s, %q)", i, callIDs[i], results[i].Text, wantIDs[i], wantTexts[i])
		}
	}
}

// Invariant: cancelling/Interrupt while a parallel group is queued behind an
// in-flight barrier tool unblocks group waiters via ctx, never runs their tool
// bodies (side effects suppressed), and settles every called slot with exactly
// one durable terminal fact (no outcome_unknown on prompt cooperative stop).
func TestToolSchedulingInterruptBehindBarrierSuppressesQueuedBodies(t *testing.T) {
	t.Parallel()

	par := tool.SafetyInfo{ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeNone}
	bar := tool.SafetyInfo{ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeWorkspace}

	bEntered := make(chan struct{}, 1)
	var qRan atomic.Int32
	bTool := &safetyTestTool{name: "bhold", safety: bar, body: func(json.RawMessage) (func(context.Context) (*tool.Result, error), error) {
		return func(ctx context.Context) (*tool.Result, error) {
			bEntered <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		}, nil
	}}
	qTool := &safetyTestTool{name: "queued", safety: par, body: func(json.RawMessage) (func(context.Context) (*tool.Result, error), error) {
		return func(context.Context) (*tool.Result, error) {
			qRan.Add(1)
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "q"}}}, nil
		}, nil
	}}

	model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call == 0 {
			return &scriptedStream{next: eventSequence([]provider.Event{
				&provider.ToolCalls{Calls: []provider.ToolCall{
					{ID: "pb", Name: "bhold", Input: `{}`},
					{ID: "pq1", Name: "queued", Input: `{}`},
					{ID: "pq2", Name: "queued", Input: `{}`},
				}},
				&provider.Finish{Reason: "tool_calls"},
			}, nil)}
		}
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.TextDelta{Text: "should not reach step 2"},
			&provider.Finish{Reason: "stop"},
		}, nil)}
	}}

	store, session := newCompactionSession(t)
	rt := startStreamingToolRuntime(t, store, model, []tool.Tool{bTool, qTool}, nil, nil)
	// Subscribe BEFORE prompting so durable tool.called events buffer in order.
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	promptSession(t, store, rt, session, "start")

	select {
	case <-bEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("barrier blocker did not enter")
	}
	assertNoSignalWithin(t, bEntered, 30*time.Millisecond, "extra barrier entries")
	if got := qRan.Load(); got != 0 {
		t.Fatalf("queued tools ran behind barrier before interrupt: qRan=%d", got)
	}
	// Barrier body entry (bEntered) only proves slot 1 was admitted and started:
	// start() persists tool.called one call at a time and checks t.ctx.Err() at
	// each iteration top (tools.go:395), so an early Interrupt can legitimately
	// stop admission of later calls. Wait until all 3 tool.called are durable
	// BEFORE interrupting so called==3 below is deterministic — while group 0's
	// barrier is still blocked, group 1 bodies still cannot run.
	callCtx, cancelCalls := context.WithTimeout(context.Background(), 10*time.Second)
	calledSeen := 0
	for calledSeen < 3 {
		ev, ok := sub.Recv(callCtx)
		if !ok {
			cancelCalls()
			t.Fatalf("subscription closed before 3 tool.called durable (saw %d): %v", calledSeen, callCtx.Err())
		}
		if ev.Type == protocol.EventToolCalled {
			calledSeen++
		}
	}
	cancelCalls()
	if got := qRan.Load(); got != 0 {
		t.Fatalf("queued bodies ran after 3 tool.called but before interrupt (barrier failed to hold): qRan=%d", got)
	}
	if !rt.Interrupt(session.ID) {
		t.Fatal("Interrupt returned false")
	}
	ex := waitTerminalExecution(t, store, session.ID)
	if ex.Status != protocol.ExecutionStatusInterrupted || ex.Reason != protocol.InterruptReasonUser {
		t.Fatalf("execution = %+v, want interrupted/user", ex)
	}
	if got := qRan.Load(); got != 0 {
		t.Errorf("queued tool bodies ran after interrupt: qRan=%d, want 0 (side effects after cancel!)", got)
	}
	summary := summarizeToolEvents(t, allEvents(t, store, session.ID))
	if len(summary.called) != 3 || summary.endedCount != 1 {
		t.Fatalf("called=%d endedCount=%d, want 3 called and 1 step.ended", len(summary.called), summary.endedCount)
	}
	for _, c := range summary.called {
		if len(summary.terminals[c.ToolCallID]) != 1 {
			t.Errorf("call %s terminals = %d, want exactly 1", c.ToolCallID, len(summary.terminals[c.ToolCallID]))
		}
		for _, ft := range summary.failTypes[c.ToolCallID] {
			if ft == "outcome_unknown" {
				t.Errorf("cooperative cancel produced outcome_unknown for %s (unnecessary straggler)", c.ToolCallID)
			}
		}
	}
}
