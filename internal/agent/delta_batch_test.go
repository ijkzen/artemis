package agent_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

type deltaEventSummary struct {
	textConcat      strings.Builder
	reasonConcat    strings.Builder
	textDeltaCount  int
	reasonEvCount   int
	maxTextDeltaPos int
	completedPos    int
	completedSeen   bool
	sawInterrupted  bool
	toolCalledPos   int
	prefixPos       int
	events          []string
}

// collectUntilEvent reads subscriber events until stopType and summarizes all
// deltas seen BEFORE that terminal event (FIFO queue order means a delta
// enqueued after terminal cannot be in this prefix).
func collectUntilEvent(t *testing.T, sub *state.Subscription, stopType string) deltaEventSummary {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s := deltaEventSummary{maxTextDeltaPos: -1, toolCalledPos: -1, prefixPos: -1}
	pos := 0
	for {
		ev, ok := sub.Recv(ctx)
		if !ok {
			t.Fatalf("subscription closed while collecting until %s: %v (dropped=%v)", stopType, ctx.Err(), isSubDropped(sub))
		}
		if ev.Type == protocol.EventMessageDelta {
			d, err := protocol.DecodeEventData(ev.Type, ev.Version, ev.Data)
			if err != nil {
				t.Fatal(err)
			}
			td := d.(*protocol.MessageDeltaData)
			s.textConcat.WriteString(td.Text)
			s.textDeltaCount++
			s.maxTextDeltaPos = pos
			if s.prefixPos < 0 && strings.Contains(td.Text, "prefix-before-tool") {
				s.prefixPos = pos
			}
		} else if ev.Type == protocol.EventMessageReasoning {
			d, err := protocol.DecodeEventData(ev.Type, ev.Version, ev.Data)
			if err != nil {
				t.Fatal(err)
			}
			rd := d.(*protocol.MessageReasoningDeltaData)
			s.reasonConcat.WriteString(rd.Text)
			s.reasonEvCount++
		} else if ev.Type == protocol.EventMessageCompleted {
			if !s.completedSeen {
				s.completedSeen = true
				s.completedPos = pos
			}
		} else if ev.Type == protocol.EventToolCalled && s.toolCalledPos < 0 {
			s.toolCalledPos = pos
		}
		s.events = append(s.events, ev.Type)
		pos++
		if ev.Type == stopType {
			if stopType == protocol.EventExecutionInterrupted {
				s.sawInterrupted = true
			}
			return s
		}
	}
}

func isSubDropped(sub *state.Subscription) bool {
	select {
	case <-sub.Dropped():
		return true
	default:
		return false
	}
}

func TestDeltaCoalescingLosslessAndBeforeCompleted(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	var events []provider.Event
	var wantText, wantReason strings.Builder
	for i := 0; i < 300; i++ {
		chunk := fmt.Sprintf("tok-%03d ", i)
		events = append(events, &provider.TextDelta{Text: chunk})
		wantText.WriteString(chunk)
		if i%10 == 0 {
			rchunk := fmt.Sprintf("think-%d ", i)
			events = append(events, &provider.ReasoningDelta{Text: rchunk})
			wantReason.WriteString(rchunk)
		}
	}
	events = append(events, &provider.Finish{Reason: "stop"})
	model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call > 0 {
			// Should not need an extra model step for pure text answer.
			return textOnlyStream("unused extra")
		}
		evs := events
		return &scriptedStream{next: eventSequence(evs, func(ctx context.Context) (provider.Event, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})}
	}}
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	runtime := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
		o.DeltaBatchWindow = 25 * time.Millisecond
		o.DeltaBatchMaxEvents = 50
		o.DeltaBatchMaxBytes = 4096
	})
	promptSession(t, store, runtime, session, "stream many small deltas")

	s := collectUntilEvent(t, sub, protocol.EventExecutionSucceeded)
	wantSHA := sha256.Sum256([]byte(wantText.String()))
	gotSHA := sha256.Sum256([]byte(s.textConcat.String()))
	if gotSHA != wantSHA {
		t.Fatalf("coalesced text SHA-256 mismatch: got text len %d want len %d", s.textConcat.Len(), wantText.Len())
	}
	wantRSHA := sha256.Sum256([]byte(wantReason.String()))
	gotRSHA := sha256.Sum256([]byte(s.reasonConcat.String()))
	if gotRSHA != wantRSHA {
		t.Fatalf("coalesced reasoning SHA-256 mismatch: got len %d want len %d", s.reasonConcat.Len(), wantReason.Len())
	}
	if s.textDeltaCount <= 0 || s.textDeltaCount >= 300 {
		t.Errorf("coalesced text.delta event count = %d, want >0 and <300 (batching reduced event count)", s.textDeltaCount)
	}
	if !s.completedSeen || s.maxTextDeltaPos >= s.completedPos {
		t.Errorf("last text delta pos %d not strictly before message.completed pos %d", s.maxTextDeltaPos, s.completedPos)
	}
	if isSubDropped(sub) {
		t.Error("subscriber was dropped during coalesced stream")
	}
	// Durable completed text is exact too.
	msgs, err := store.ListMessages(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundFull := false
	for _, m := range msgs {
		if m.Role == protocol.MessageRoleAssistant && m.Text == wantText.String() {
			foundFull = true
		}
	}
	if !foundFull {
		t.Error("durable assistant message text does not equal exact provider text")
	}
}

func TestDeltaCoalescingFlushesBeforeToolBoundary(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	if err := os.WriteFile(filepath.Join(session.Directory, "b.txt"), []byte("hello read\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call == 0 {
			return &scriptedStream{next: eventSequence([]provider.Event{
				&provider.TextDelta{Text: "prefix-before-tool"},
				&provider.ToolCalls{Calls: []provider.ToolCall{{
					ID: "tb-call", Name: "read", Input: `{"path":"b.txt"}`,
				}}},
				&provider.Finish{Reason: "tool_calls"},
			}, nil)}
		}
		return textOnlyStream("done after tool")
	}}
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{&tool.Read{}}, nil, func(o *agent.Options) {
		o.DeltaBatchWindow = 5 * time.Second // huge window: only flushSync boundary can emit text before tool.called
		o.DeltaBatchMaxBytes = 1 << 20
		o.DeltaBatchMaxEvents = 1 << 20
	})
	promptSession(t, store, runtime, session, "text then tool call")

	s := collectUntilEvent(t, sub, protocol.EventExecutionSucceeded)
	if !strings.Contains(s.textConcat.String(), "prefix-before-tool") {
		t.Fatalf("text concat missing prefix: %q", s.textConcat.String())
	}
	if s.prefixPos < 0 || s.toolCalledPos < 0 || s.prefixPos >= s.toolCalledPos {
		t.Fatalf("prefix text delta pos = %d vs first tool.called pos = %d, want text delta strictly before tool.called (flushSync boundary)", s.prefixPos, s.toolCalledPos)
	}
}

func TestDeltaCoalescingInterruptFlushesTailBeforeInterrupted(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	chunks := []string{"t1-", "t2-", "t3"}
	deltasEmitted := make(chan struct{})
	evs := make([]provider.Event, 0, len(chunks))
	for _, c := range chunks {
		evs = append(evs, &provider.TextDelta{Text: c})
	}
	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
			if index < len(evs) {
				return evs[index], nil
			}
			if index == len(evs) {
				close(deltasEmitted)
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}}
	}}
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	runtime := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
		o.DeltaBatchWindow = 2 * time.Second // long window -> timer cannot flush during this test
		o.DeltaBatchMaxBytes = 1 << 20
		o.DeltaBatchMaxEvents = 10000
	})
	promptSession(t, store, runtime, session, "interrupt with pending tail text")
	receiveUnit(t, deltasEmitted, "all three deltas emitted by provider")
	runtime.Interrupt(session.ID)

	s := collectUntilEvent(t, sub, protocol.EventExecutionInterrupted)
	if s.textConcat.String() != "t1-t2-t3" {
		t.Fatalf("interrupt tail text before execution.interrupted = %q, want exact %q (tail flush missing or late)", s.textConcat.String(), "t1-t2-t3")
	}
	if !s.sawInterrupted {
		t.Fatal("expected interrupted summary")
	}
}

func TestDeltaBatchOffPublishesEveryDelta(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	const n = 80
	var evs []provider.Event
	var want strings.Builder
	for i := 0; i < n; i++ {
		c := fmt.Sprintf("x%02d", i)
		evs = append(evs, &provider.TextDelta{Text: c})
		want.WriteString(c)
	}
	evs = append(evs, &provider.Finish{Reason: "stop"})
	model := &scriptedProvider{streamFor: func(int, provider.Request) provider.Stream {
		return &scriptedStream{next: eventSequence(evs, func(ctx context.Context) (provider.Event, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})}
	}}
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	runtime := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
		o.DeltaBatchWindow = -1 // explicitly disabled
	})
	promptSession(t, store, runtime, session, "off coalescing")

	s := collectUntilEvent(t, sub, protocol.EventExecutionSucceeded)
	if s.textDeltaCount != n {
		t.Fatalf("with DeltaBatchWindow=-1 text.delta event count = %d, want exact %d (per-delta immediate)", s.textDeltaCount, n)
	}
	if s.textConcat.String() != want.String() {
		t.Fatalf("off text mismatch")
	}
}
