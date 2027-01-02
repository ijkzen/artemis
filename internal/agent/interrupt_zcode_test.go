package agent_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

const (
	interruptMarkerPlain     = "[Request interrupted by user]"
	interruptMarkerToolPlain = "[Request interrupted by user for tool use]"
	userStoppedToolTextConst = "The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). STOP what you are doing and wait for the user to tell you how to proceed."
)

func userMessageOccurrences(messages []provider.Message, text string) int {
	n := 0
	for _, m := range messages {
		if m.Role == provider.RoleUser && strings.TrimSpace(m.Text) == text {
			n++
		}
	}
	return n
}

// Invariant (ZCode stop): interrupting a turn consumes its inbox item so the
// prompt stays in messages exactly once, never re-queues or re-runs, writes
// one hidden model-only marker, and replays marker + partial reply + next
// prompt to the next model request in causal order.
func TestUserStopConsumesItemKeepsBubbleAndAppendsHiddenMarker(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	ctx := context.Background()
	streamEntered := make(chan struct{})
	var enterOnce sync.Once
	providerImpl := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call == 0 {
			return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
				if index == 0 {
					return &provider.TextDelta{Text: "partial answer"}, nil
				}
				enterOnce.Do(func() { close(streamEntered) })
				<-ctx.Done()
				return nil, ctx.Err()
			}}
		}
		return textOnlyStream("reply after stop")
	}}
	runtime := startDeclineRuntime(t, store, providerImpl, nil, nil, nil)
	promptSession(t, store, runtime, session, "original prompt")
	recvControlValue(t, streamEntered, "first model stream started")

	if !runtime.Interrupt(session.ID) {
		t.Fatal("Interrupt reported no open execution")
	}
	stopped := waitTerminalExecution(t, store, session.ID)
	if stopped.Status != protocol.ExecutionStatusInterrupted || stopped.Reason != protocol.InterruptReasonUser {
		t.Fatalf("execution = %+v, want interrupted/user", stopped)
	}

	if open, err := store.ListInbox(ctx, session.ID); err != nil || len(open) != 0 {
		t.Fatalf("ListInbox after stop = %+v, %v; want empty (item consumed, never reset)", open, err)
	}
	now, err := store.GetSession(ctx, session.ID)
	if err != nil || now.InboxPaused {
		t.Fatalf("session after stop = %+v, %v; want unpaused when no other items queued", now, err)
	}
	messages, err := store.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	notices, err := store.MessageNotices(ctx, session.ID)
	if err != nil {
		t.Fatalf("MessageNotices: %v", err)
	}
	markers := 0
	promptBubbles := 0
	for _, m := range messages {
		if notices[m.ID] == protocol.MessageNoticeInterrupt {
			markers++
			if m.Text != interruptMarkerPlain {
				t.Errorf("marker text = %q, want %q", m.Text, interruptMarkerPlain)
			}
		} else if m.Role == protocol.MessageRoleUser && m.Text == "original prompt" {
			promptBubbles++
		}
	}
	if markers != 1 || promptBubbles != 1 {
		t.Fatalf("markers=%d promptBubbles=%d, want exactly 1 each", markers, promptBubbles)
	}
	if countDurableEvents(t, store, session.ID, protocol.EventInboxReset) != 0 ||
		countDurableEvents(t, store, session.ID, protocol.EventInboxConsumed) != 1 {
		t.Fatal("user stop emitted inbox.reset or wrong inbox.consumed count")
	}

	// Next prompt is a fresh turn on top of the transcript; model sees the
	// original prompt once, partial assistant reply, hidden marker, then next.
	promptSession(t, store, runtime, session, "follow-up prompt")
	if !waitUntilCond(t, 10*time.Second, func() bool { return providerImpl.calls() >= 2 }) {
		t.Fatal("second model request never started")
	}
	// Wait for the second assistant completion, not the previous terminal row.
	if !waitUntilCond(t, 10*time.Second, func() bool {
		msgs, err := store.ListMessages(ctx, session.ID)
		if err != nil {
			return false
		}
		for _, m := range msgs {
			if m.Role == protocol.MessageRoleAssistant && m.Text == "reply after stop" &&
				m.Status == protocol.MessageStatusComplete {
				return true
			}
		}
		return false
	}) {
		t.Fatal("second assistant reply never completed durably")
	}

	req := providerImpl.request(1)
	if userMessageOccurrences(req.Messages, "original prompt") != 1 {
		t.Errorf("second request original prompt occurrences != 1")
	}
	if userMessageOccurrences(req.Messages, interruptMarkerPlain) != 1 {
		t.Errorf("second request interrupt marker occurrences != 1")
	}
	if userMessageOccurrences(req.Messages, "follow-up prompt") != 1 {
		t.Errorf("second request follow-up prompt occurrences != 1")
	}
	idx := func(pred func(provider.Message) bool) int {
		for i, m := range req.Messages {
			if pred(m) {
				return i
			}
		}
		return -1
	}
	partialIdx := idx(func(m provider.Message) bool {
		return m.Role == provider.RoleAssistant && strings.Contains(m.Text, "partial answer")
	})
	markerIdx := idx(func(m provider.Message) bool {
		return m.Role == provider.RoleUser && strings.TrimSpace(m.Text) == interruptMarkerPlain
	})
	nextIdx := idx(func(m provider.Message) bool {
		return m.Role == provider.RoleUser && strings.TrimSpace(m.Text) == "follow-up prompt"
	})
	if partialIdx < 0 || partialIdx >= markerIdx || markerIdx >= nextIdx {
		t.Errorf("request order partial=%d marker=%d next=%d, want partial < marker < next", partialIdx, markerIdx, nextIdx)
	}
}

// Invariant (ZCode interrupt-marker.ts): a stop during a tool batch persists
// the tool-use marker, keeps each cancelled tool's own Error.Message for the
// card, and substitutes ZCode's fixed stopped-tool result text ONLY in the
// next model request's tool result.
func TestUserStopInToolBatchWritesToolUseMarkerAndStoppedToolModelResult(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	ctx := context.Background()
	toolStarted := make(chan struct{})
	var startOnce sync.Once
	providerImpl := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call == 0 {
			return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
				if index == 0 {
					return &provider.ToolCalls{Calls: []provider.ToolCall{{
						ID: "call-stop-1", Name: "guarded", Input: `{}`,
					}}}, nil
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}}
		}
		return textOnlyStream("after tool stop")
	}}
	tools := []tool.Tool{guardedPlan(func(runCtx context.Context) (*tool.Result, error) {
		startOnce.Do(func() { close(toolStarted) })
		<-runCtx.Done()
		return nil, runCtx.Err()
	})}
	runtime := startDeclineRuntime(t, store, providerImpl, tools, nil, nil)
	promptSession(t, store, runtime, session, "run a guarded tool")
	recvControlValue(t, toolStarted, "guarded tool entered Run")

	runtime.Interrupt(session.ID)
	stopped := waitTerminalExecution(t, store, session.ID)
	if stopped.Status != protocol.ExecutionStatusInterrupted {
		t.Fatalf("execution = %+v, want interrupted", stopped)
	}

	exchanges, err := store.ToolExchanges(ctx, session.ID)
	if err != nil || len(exchanges) != 1 || exchanges[0].Error == nil {
		t.Fatalf("tool exchanges = %+v, %v; want one failed exchange", exchanges, err)
	}
	ex := exchanges[0]
	if ex.Error.Type != "aborted" || !protocol.ToolUserStoppedFlag(ex.Error.Metadata) {
		t.Errorf("tool error type/metadata = %q / %s, want aborted with userStopped flag", ex.Error.Type, string(ex.Error.Metadata))
	}
	if ex.Error.Message == userStoppedToolTextConst {
		t.Errorf("durable card Error.Message was replaced with model-only text")
	}

	messages, err := store.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	notices, err := store.MessageNotices(ctx, session.ID)
	if err != nil {
		t.Fatalf("MessageNotices: %v", err)
	}
	sawToolUseMarker := false
	for _, m := range messages {
		if notices[m.ID] == protocol.MessageNoticeInterrupt && m.Text == interruptMarkerToolPlain {
			sawToolUseMarker = true
		}
	}
	if !sawToolUseMarker {
		t.Fatalf("tool-use interrupt marker message missing from durable messages")
	}

	promptSession(t, store, runtime, session, "continue differently")
	if !waitUntilCond(t, 10*time.Second, func() bool { return providerImpl.calls() >= 2 }) {
		t.Fatal("second model request after tool stop never started")
	}
	if !waitUntilCond(t, 10*time.Second, func() bool {
		msgs, err := store.ListMessages(ctx, session.ID)
		if err != nil {
			return false
		}
		for _, m := range msgs {
			if m.Role == protocol.MessageRoleAssistant && m.Text == "after tool stop" &&
				m.Status == protocol.MessageStatusComplete {
				return true
			}
		}
		return false
	}) {
		t.Fatal("assistant after tool stop never completed")
	}

	req := providerImpl.request(1)
	foundToolResult := false
	for _, m := range req.Messages {
		if m.Role == provider.RoleTool {
			foundToolResult = true
			if m.Text != userStoppedToolTextConst {
				t.Errorf("model tool result text = %q, want ZCode user-stopped instruction", m.Text)
			}
		}
	}
	if !foundToolResult {
		t.Fatalf("second request has no tool result paired to cancelled call")
	}
}

// Invariant (ZCode keepQueueAndSend): WakeItem runs one chosen pending item
// immediately through a paused queue, while all older queue items and the
// pause flag itself remain held until an explicit resume.
func TestWakeItemBypassesPausedQueueForOneItemOnly(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	ctx := context.Background()
	model := fake.New(
		fake.Step{Deltas: []string{"a"}, Hold: func(holdCtx context.Context) { <-holdCtx.Done() }},
		fake.Step{Deltas: []string{"D reply"}},
		fake.Step{Deltas: []string{"B reply"}},
		fake.Step{Deltas: []string{"C reply"}},
	)
	runtime := startRuntime(t, store, model, nil)
	promptSession(t, store, runtime, session, "prompt A")
	b := admitQueuedPrompt(t, store, session, "queued B")
	c := admitQueuedPrompt(t, store, session, "queued C")

	if !waitUntilCond(t, 10*time.Second, func() bool { return model.Calls() >= 1 }) {
		t.Fatal("turn A model call never started")
	}
	if !runtime.Interrupt(session.ID) {
		t.Fatal("Interrupt found no active execution")
	}
	waitTerminalExecution(t, store, session.ID)
	now, err := store.GetSession(ctx, session.ID)
	if err != nil || !now.InboxPaused || now.InboxPauseReason != protocol.InboxPauseStopped {
		t.Fatalf("session after stop = %+v, %v; want paused/stopped with B,C queued", now, err)
	}

	// Admit D and dispatch just D via WakeItem while B and C stay paused.
	_, dItem, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "prompt D", Delivery: protocol.InboxDeliveryQueue,
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt D: %v", err)
	}
	runtime.WakeItem(ctx, session.ID, session.WorkspaceID, dItem.ID)

	// D consumed by its turn and B,C still the pending items proves D's turn
	// ran alone without unpausing B or C.
	if !waitUntilCond(t, 10*time.Second, func() bool {
		dNow, getErr := store.GetInboxItem(ctx, dItem.ID)
		if getErr != nil || dNow.State != protocol.InboxStateConsumed {
			return false
		}
		items, listErr := store.ListPendingItems(ctx, session.ID)
		if listErr != nil || len(items) != 2 || items[0].ID != b.ID || items[1].ID != c.ID {
			return false
		}
		s, sessErr := store.GetSession(ctx, session.ID)
		return sessErr == nil && s.InboxPaused
	}) {
		t.Fatal("D was not consumed alone while B,C stayed pending and queue stayed paused")
	}

	// Delivery ledger: D was delivered once (to its turn) while B and C have
	// zero deliveries so far (their messages table rows exist from admission,
	// but their queue items were never delivered as turns).
	deliveries := map[string]int{}
	for _, ev := range allEvents(t, store, session.ID) {
		if ev.Type == protocol.EventInboxDelivered {
			var data protocol.InboxDeliveredData
			if err := json.Unmarshal(ev.Data, &data); err != nil {
				t.Fatal(err)
			}
			deliveries[data.ItemID]++
		}
	}
	if deliveries[dItem.ID] != 1 || deliveries[b.ID] != 0 || deliveries[c.ID] != 0 {
		t.Errorf("deliveries while queue held: D=%d B=%d C=%d, want D=1 B=0 C=0",
			deliveries[dItem.ID], deliveries[b.ID], deliveries[c.ID])
	}

	// Explicit resume drains B and C; every item was delivered at most once.
	if err := store.ResumeInbox(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	if !waitUntilCond(t, 10*time.Second, func() bool {
		items, err := store.ListInbox(ctx, session.ID)
		return err == nil && len(items) == 0 && model.Calls() == 4
	}) {
		t.Fatalf("queue resume did not drain B and C to 4 model calls (calls=%d)", model.Calls())
	}

	deliveries = map[string]int{}
	for _, ev := range allEvents(t, store, session.ID) {
		if ev.Type == protocol.EventInboxDelivered {
			var data protocol.InboxDeliveredData
			if err := json.Unmarshal(ev.Data, &data); err != nil {
				t.Fatal(err)
			}
			deliveries[data.ItemID]++
		}
	}
	for id, wantOnce := range map[string]int{b.ID: 1, c.ID: 1, dItem.ID: 1} {
		if deliveries[id] != wantOnce {
			t.Errorf("item %s delivered %d times, want 1", id, deliveries[id])
		}
	}
}
