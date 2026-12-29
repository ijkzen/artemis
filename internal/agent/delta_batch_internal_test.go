package agent

import (
	"context"
	"io"
	"log/slog"
	"runtime"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func deltaBatchTestRuntime(t *testing.T) (*Runtime, *state.Store, *state.Session) {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	wsDir := t.TempDir()
	ws, err := store.RegisterWorkspace(ctx, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := store.CreateSession(ctx, ws.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	rt := New(store, Options{Provider: intBenchDefaultProvider(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	return rt, store, sess
}

// withDefaults pins default window/thresholds and negative-off semantics.
func TestDeltaBatchOptionsWithDefaults(t *testing.T) {
	t.Parallel()

	if DefaultDeltaBatchWindow <= 0 || DefaultDeltaBatchMaxBytes != 4096 || DefaultDeltaBatchMaxEvents != 128 {
		t.Fatalf("defaults window=%v maxBytes=%d maxEvents=%d invalid", DefaultDeltaBatchWindow, DefaultDeltaBatchMaxBytes, DefaultDeltaBatchMaxEvents)
	}
	d := (Options{}).withDefaults()
	if d.DeltaBatchWindow != DefaultDeltaBatchWindow || d.DeltaBatchMaxBytes != 4096 || d.DeltaBatchMaxEvents != 128 {
		t.Fatalf("default normalized options = %+v", d)
	}
	off := (Options{DeltaBatchWindow: -1}).withDefaults()
	if off.DeltaBatchWindow != -1 {
		t.Fatalf("negative DeltaBatchWindow must disable batching (preserve -1), got %v", off.DeltaBatchWindow)
	}
	custom := (Options{DeltaBatchWindow: 50 * time.Millisecond, DeltaBatchMaxBytes: 1024, DeltaBatchMaxEvents: 32}).withDefaults()
	if custom.DeltaBatchWindow != 50*time.Millisecond || custom.DeltaBatchMaxBytes != 1024 || custom.DeltaBatchMaxEvents != 32 {
		t.Fatalf("custom overrides lost: %+v", custom)
	}
}

// Trailing timer flushes a trickle delta WITHOUT needing another token and
// WITHOUT needing close(); event arrives within bounded multiple of window.
func TestDeltaBatcherTrailingTimerFlushesWithoutMoreDeltas(t *testing.T) {
	t.Parallel()

	rt, _, sess := deltaBatchTestRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sub := storeOf(rt).SubscribeSession(sess.ID)
	defer sub.Close()

	const window = 30 * time.Millisecond
	dc := newDeltaBatcher(rt, sess.ID, sess.WorkspaceID, "msg_trickle", window, 1<<20, 1<<20)
	defer dc.close()

	dc.add(false, "hello-trickle")
	start := time.Now()
	ev, ok := sub.Recv(ctx)
	if !ok {
		t.Fatalf("trailing timer did not flush without close or more tokens: %v", ctx.Err())
	}
	if time.Since(start) > time.Second {
		t.Errorf("trailing flush took %v, want <1s (window 30ms)", time.Since(start))
	}
	if ev.Type != protocol.EventMessageDelta {
		t.Fatalf("event type = %s, want message.delta", ev.Type)
	}
}

// Threshold count and byte triggers flush long BEFORE a 2s time window.
func TestDeltaBatcherCountAndByteThresholdsBeatLongWindow(t *testing.T) {
	t.Parallel()

	t.Run("count threshold 3", func(t *testing.T) {
		t.Parallel()
		rt, _, sess := deltaBatchTestRuntime(t)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		sub := storeOf(rt).SubscribeSession(sess.ID)
		defer sub.Close()
		dc := newDeltaBatcher(rt, sess.ID, sess.WorkspaceID, "m1", 2*time.Second, 1<<20, 3)
		defer dc.close()

		dc.add(false, "a")
		dc.add(false, "b")
		dc.add(false, "c")
		start := time.Now()
		ev, ok := sub.Recv(ctx)
		if !ok {
			t.Fatal("count threshold failed to flush before 2s window")
		}
		if time.Since(start) > time.Second {
			t.Errorf("count threshold flush took %v, want well below 2s window", time.Since(start))
		}
		_ = ev
	})

	t.Run("byte threshold 8", func(t *testing.T) {
		t.Parallel()
		rt, _, sess := deltaBatchTestRuntime(t)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		sub := storeOf(rt).SubscribeSession(sess.ID)
		defer sub.Close()
		dc := newDeltaBatcher(rt, sess.ID, sess.WorkspaceID, "m2", 2*time.Second, 8, 1<<20)
		defer dc.close()

		dc.add(false, "12345")
		dc.add(false, "67890") // 10 bytes >= maxBytes 8 -> immediate flush
		_, ok := sub.Recv(ctx)
		if !ok {
			t.Fatal("byte threshold failed to flush before 2s window")
		}
	})
}

// Adjacent-only merging and exact cross-kind arrival order (text, reasoning,
// text) on one deterministic synchronous flush; close() is idempotent and
// flushes tail exactly once; worker goroutine exits and joins.
func TestDeltaBatcherMergeOrderCloseAndGoroutineJoin(t *testing.T) {
	t.Parallel()

	rt, _, sess := deltaBatchTestRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sub := storeOf(rt).SubscribeSession(sess.ID)
	defer sub.Close()

	before := runtime.NumGoroutine()
	dc := newDeltaBatcher(rt, sess.ID, sess.WorkspaceID, "m3", time.Hour, 1<<20, 1<<20)
	dc.add(false, "a1")
	dc.add(false, "a2") // merges adjacent text -> "a1a2"
	dc.add(true, "r1")  // kind switch -> separate reasoning part
	dc.add(false, "b1") // kind switch -> new text part
	dc.flushSync()

	want := []struct {
		typ  string
		text string
	}{
		{protocol.EventMessageDelta, "a1a2"},
		{protocol.EventMessageReasoning, "r1"},
		{protocol.EventMessageDelta, "b1"},
	}
	for i, w := range want {
		ev, ok := sub.Recv(ctx)
		if !ok {
			t.Fatalf("missing event %d: %v", i, ctx.Err())
		}
		if ev.Type != w.typ {
			t.Fatalf("event %d type = %s, want %s (cross-kind order changed)", i, ev.Type, w.typ)
		}
		d, err := protocol.DecodeEventData(ev.Type, ev.Version, ev.Data)
		if err != nil {
			t.Fatal(err)
		}
		var gotText string
		switch typed := d.(type) {
		case *protocol.MessageDeltaData:
			gotText = typed.Text
		case *protocol.MessageReasoningDeltaData:
			gotText = typed.Text
		}
		if gotText != w.text {
			t.Errorf("event %d text = %q, want %q (adjacent merge wrong)", i, gotText, w.text)
		}
	}

	// Tail add then close: close flushes tail and joins worker; second close no-op.
	dc.add(false, "tail-chunk")
	dc.close()
	dc.close()
	select {
	case <-dc.doneCh:
	default:
		t.Fatal("close returned before worker goroutine exited (doneCh not closed)")
	}
	tailEv, ok := sub.Recv(ctx)
	if !ok {
		t.Fatal("tail chunk not published by close")
	}
	_ = tailEv

	// Bulk 200 create/close cycles must not leak worker goroutines.
	for i := 0; i < 200; i++ {
		c := newDeltaBatcher(rt, sess.ID, sess.WorkspaceID, "m_bulk", time.Hour, 1<<20, 1<<20)
		c.add(false, "x")
		c.close()
	}
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > before+2 {
		t.Errorf("goroutines after 200 batcher create/close = %d, before = %d (leak)", got, before)
	}
}

func storeOf(r *Runtime) *state.Store { return r.store }
