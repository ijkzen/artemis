package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

type internalGraceTool struct {
	entered   chan struct{}
	release   chan struct{}
	runExited atomic.Bool
}

func (t *internalGraceTool) Name() string        { return "uncoop_wait" }
func (t *internalGraceTool) Description() string { return "test uncooperative tool" }
func (t *internalGraceTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (t *internalGraceTool) Prepare(json.RawMessage, *tool.Env) (*tool.Plan, error) {
	return &tool.Plan{Run: func(ctx context.Context) (*tool.Result, error) {
		close(t.entered)
		<-ctx.Done()
		<-t.release
		t.runExited.Store(true)
		return nil, ctx.Err()
	}}, nil
}

type internalAllowGate struct{}

func (internalAllowGate) Authorize(context.Context, permission.Request) error { return nil }

// Options.ToolCancelGrace default (250ms) and non-positive normalization are
// pinned so callers never accidentally re-enable unbounded waits.
func TestToolCancelGraceWithDefaults(t *testing.T) {
	t.Parallel()

	if DefaultToolCancelGrace != 250*time.Millisecond {
		t.Fatalf("DefaultToolCancelGrace = %v, want 250ms", DefaultToolCancelGrace)
	}
	if got := (Options{}).withDefaults().ToolCancelGrace; got != DefaultToolCancelGrace {
		t.Errorf("zero ToolCancelGrace default = %v, want %v", got, DefaultToolCancelGrace)
	}
	if got := (Options{ToolCancelGrace: -time.Second}).withDefaults().ToolCancelGrace; got != DefaultToolCancelGrace {
		t.Errorf("negative ToolCancelGrace default = %v, want %v", got, DefaultToolCancelGrace)
	}
	if got := (Options{ToolCancelGrace: 75 * time.Millisecond}).withDefaults().ToolCancelGrace; got != 75*time.Millisecond {
		t.Errorf("positive ToolCancelGrace override = %v, want 75ms", got)
	}
}

// Directly exercises stepTools.wait()'s cancel branch: tools started and still
// running when attempt ctx cancels; wait() must return within grace without
// waiting for Run to return, and pair the call with outcome_unknown.
func TestStepToolsWaitCancelBranchBoundedByGrace(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	ws, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	sess, err := store.CreateSession(ctx, ws.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	msg, _, err := store.AdmitPrompt(ctx, sess.ID,
		state.Prompt{Text: "go", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}

	gt := &internalGraceTool{entered: make(chan struct{}), release: make(chan struct{})}
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(gt.release) }) }
	defer releaseFn()

	tools := tool.NewRuntime(tool.Options{Tools: []tool.Tool{gt}, Gate: internalAllowGate{}})
	runtime := New(store, Options{
		Provider:        intBenchDefaultProvider(),
		Tools:           tools,
		Model:           "bench/model",
		ToolCancelGrace: 60 * time.Millisecond,
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	parentCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := newStepTools(parentCtx, runtime, sess.ID, ws.ID, &activeExecution{})
	if err := s.start(msg.ID, []provider.ToolCall{{ID: "prov-1", Name: "uncoop_wait", Input: `{}`}}); err != nil {
		t.Fatalf("start: %v", err)
	}
	select {
	case <-gt.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for tool Run entry")
	}

	waitErrCh := make(chan error, 1)
	go func() { waitErrCh <- s.wait() }()
	// Cancel while tools are still parked in wait/drain.
	cancel()

	select {
	case err := <-waitErrCh:
		_ = err // nil or ctx-related error acceptable; timing and ledger below are the contract
	case <-time.After(3 * time.Second):
		t.Fatal("stepTools.wait() did not return within grace after ctx cancel (still unbounded)")
	}
	if gt.runExited.Load() {
		t.Fatal("wait() only returned after uncooperative Run exited (cancel branch not bounded)")
	}

	sl := s.slots[0]
	sl.mu.Lock()
	closedUnknown := sl.closedUnknown
	sl.mu.Unlock()
	if !closedUnknown {
		t.Fatal("slot closedUnknown = false after grace expiry, want true")
	}
	if open, err := store.OpenToolCalls(ctx, sess.ID); err != nil || len(open) != 0 {
		t.Fatalf("open tool calls after bounded wait = %v err=%v, want none", open, err)
	}
	if got := runtime.RunningAbandonedTools(); got != 1 {
		t.Fatalf("RunningAbandonedTools after bounded wait = %d, want 1", got)
	}

	// Release straggler and verify it exits cleanly and counter returns to 0
	// without writing a second terminal or flipping exchange status.
	releaseFn()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for runtime.RunningAbandonedTools() != 0 {
		select {
		case <-ticker.C:
		case <-timer.C:
			t.Fatalf("straggler never exited after release (RunningAbandonedTools=%d)", runtime.RunningAbandonedTools())
		}
	}
	exchanges, err := store.ToolExchanges(ctx, sess.ID)
	if err != nil || len(exchanges) != 1 || exchanges[0].Status != "error" ||
		exchanges[0].Error == nil || exchanges[0].Error.Type != "outcome_unknown" {
		t.Fatalf("ToolExchanges after straggler exit = %+v err=%v, want 1 outcome_unknown", exchanges, err)
	}
}
