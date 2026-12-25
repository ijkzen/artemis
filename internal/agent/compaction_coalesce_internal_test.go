package agent

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Invariants protected here:
// - Two CompactSession calls that overlap in time on one session share one
//   summary run and return the same compaction record, even when the second
//   goroutine is scheduled late; a channel barrier rather than a sleep decides
//   when the leader may finish.
// - A coalesced follower cancelling its own context leaves promptly without
//   aborting the leader's compaction, and settled flights leave no map entry.

type coalesceGateProvider struct {
	started chan struct{}
	release <-chan struct{}
	calls   atomic.Int32
}

func (p *coalesceGateProvider) Stream(_ context.Context, req provider.Request) (provider.Stream, error) {
	var text strings.Builder
	for _, m := range req.Messages {
		text.WriteString(m.Text)
		text.WriteByte('\n')
	}
	if strings.Contains(text.String(), "Summarize only what") {
		p.calls.Add(1)
		p.started <- struct{}{}
		return &coalesceGateStream{text: validCoalesceSummary(), release: p.release}, nil
	}
	return &coalesceGateStream{text: "ordinary answer"}, nil
}

type coalesceGateStream struct {
	text    string
	release <-chan struct{}
	step    int
}

func (s *coalesceGateStream) Next(ctx context.Context) (provider.Event, error) {
	switch s.step {
	case 0:
		s.step++
		return &provider.TextDelta{Text: s.text}, nil
	case 1:
		s.step++
		if s.release != nil {
			select {
			case <-s.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return &provider.Finish{Reason: "stop"}, nil
}

func (s *coalesceGateStream) Close() error { return nil }

func validCoalesceSummary() string {
	var b strings.Builder
	b.WriteString("# Session summary\n\n")
	for _, heading := range compactionHeadings {
		b.WriteString("## " + heading + "\nNone.\n\n")
	}
	return b.String()
}

func startCoalesceRuntime(t *testing.T, p provider.Provider) (*Runtime, string) {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ws, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, ws.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	for _, turn := range [][2]string{{"old question", "old answer"}, {"recent question", "recent answer"}} {
		_, item, err := store.AdmitPrompt(ctx, session.ID,
			state.Prompt{Text: turn[0], Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
		if err != nil {
			t.Fatalf("AdmitPrompt: %v", err)
		}
		assistantID := protocol.NewID(protocol.PrefixMessage)
		if _, err := store.AppendBatch(ctx, session.ID,
			eventInput(protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: assistantID, Step: 1}),
			eventInput(protocol.EventMessageCompleted, &protocol.MessageCompletedData{MessageID: assistantID, Text: turn[1]}),
			eventInput(protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: item.ID}),
		); err != nil {
			t.Fatalf("AppendBatch turn: %v", err)
		}
	}
	r := New(store, Options{
		Provider:   p,
		RetryDelay: func(int) time.Duration { return time.Millisecond },
	})
	r.Start(ctx)
	t.Cleanup(func() { _ = r.Shutdown(context.Background()) })
	return r, session.ID
}

type coalesceResult struct {
	record *state.Compaction
	err    error
}

func TestCompactSessionCoalescesConcurrentCallersBeforeCompletion(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	p := &coalesceGateProvider{started: make(chan struct{}, 4), release: release}
	r, sessionID := startCoalesceRuntime(t, p)
	ctx := context.Background()

	results := make(chan coalesceResult, 2)
	for i := 0; i < 2; i++ {
		go func() {
			rec, err := r.CompactSession(ctx, sessionID)
			results <- coalesceResult{record: rec, err: err}
		}()
	}

	select {
	case <-p.started:
	case <-time.After(10 * time.Second):
		t.Fatal("leader summary never started")
	}
	r.mu.Lock()
	call := r.compactInflight[sessionID]
	r.mu.Unlock()
	if call == nil {
		t.Fatal("leader did not register its in-flight call before starting the summary")
	}
	// Deterministic barrier: do not release the summary stream until the
	// second caller is attached to the leader's flight.
	select {
	case <-call.joined:
	case <-time.After(10 * time.Second):
		t.Fatal("second concurrent CompactSession caller never joined the in-flight call")
	}
	close(release)

	var a, b coalesceResult
	for i := 0; i < 2; i++ {
		select {
		case res := <-results:
			if i == 0 {
				a = res
			} else {
				b = res
			}
		case <-time.After(10 * time.Second):
			t.Fatal("coalesced caller did not return after release")
		}
	}
	if a.err != nil || b.err != nil {
		t.Fatalf("coalesced errors = %v / %v", a.err, b.err)
	}
	if a.record == nil || b.record == nil || a.record.ID != b.record.ID {
		t.Fatalf("coalesced records differ or are nil: a=%v b=%v", a.record != nil, b.record != nil)
	}
	if got := p.calls.Load(); got != 1 {
		t.Errorf("summary model calls = %d, want 1", got)
	}
	r.mu.Lock()
	remaining := len(r.compactInflight)
	r.mu.Unlock()
	if remaining != 0 {
		t.Errorf("compactInflight entries after completion = %d, want 0 (no leaked entry)", remaining)
	}
}

func TestCompactSessionCoalescedFollowerCancelsIndependently(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	p := &coalesceGateProvider{started: make(chan struct{}, 4), release: release}
	r, sessionID := startCoalesceRuntime(t, p)

	leaderDone := make(chan coalesceResult, 1)
	go func() {
		rec, err := r.CompactSession(context.Background(), sessionID)
		leaderDone <- coalesceResult{record: rec, err: err}
	}()
	select {
	case <-p.started:
	case <-time.After(10 * time.Second):
		t.Fatal("leader summary never started")
	}

	followerCtx, cancelFollower := context.WithCancel(context.Background())
	followerDone := make(chan coalesceResult, 1)
	go func() {
		rec, err := r.CompactSession(followerCtx, sessionID)
		followerDone <- coalesceResult{record: rec, err: err}
	}()

	r.mu.Lock()
	call := r.compactInflight[sessionID]
	r.mu.Unlock()
	if call == nil {
		t.Fatal("in-flight call missing")
	}
	select {
	case <-call.joined:
	case <-time.After(10 * time.Second):
		t.Fatal("follower never joined")
	}
	cancelFollower()
	select {
	case res := <-followerDone:
		if res.err != context.Canceled {
			t.Errorf("cancelled follower error = %v, want context.Canceled", res.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled follower did not leave while leader still held the gate")
	}

	close(release)
	select {
	case res := <-leaderDone:
		if res.err != nil || res.record == nil {
			t.Fatalf("leader result failed after follower cancelled: err=%v nilRecord=%v", res.err, res.record == nil)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("leader did not finish after release")
	}
	if got := p.calls.Load(); got != 1 {
		t.Errorf("summary model calls = %d, want 1", got)
	}
}
