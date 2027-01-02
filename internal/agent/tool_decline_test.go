package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/question"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

type ctxGate func(ctx context.Context, req permission.Request) error

func (f ctxGate) Authorize(ctx context.Context, req permission.Request) error {
	return f(ctx, req)
}

func startDeclineRuntime(t *testing.T, store *state.Store, model provider.Provider, tools []tool.Tool,
	gate tool.Authorizer, questions tool.QuestionAsker) *agent.Runtime {
	t.Helper()
	if gate == nil {
		gate = allowAll{}
	}
	runtime := agent.New(store, agent.Options{
		Provider: model,
		Tools: tool.NewRuntime(tool.Options{
			Tools:     tools,
			Gate:      gate,
			Questions: questions,
		}),
		RetryDelay: func(int) time.Duration { return time.Millisecond },
	})
	runtime.Start(context.Background())
	t.Cleanup(func() { _ = runtime.Shutdown(context.Background()) })
	return runtime
}

func recvControlValue[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

func guardedPlan(run func(ctx context.Context) (*tool.Result, error)) *planTool {
	return &planTool{name: "guarded", prepare: func(json.RawMessage) (*tool.Plan, error) {
		return &tool.Plan{
			Checks: []permission.Check{{Action: "guarded", Resource: "item"}},
			Run:    run,
		}, nil
	}}
}

func oneToolStream(name, providerID string) *scriptedStream {
	return &scriptedStream{next: eventSequence([]provider.Event{
		&provider.ToolCalls{Calls: []provider.ToolCall{{ID: providerID, Name: name, Input: `{}`}}},
		&provider.Finish{Reason: "tool_calls"},
	}, nil)}
}

func textOnlyStream(text string) *scriptedStream {
	return &scriptedStream{next: eventSequence([]provider.Event{
		&provider.TextDelta{Text: text},
		&provider.Finish{Reason: "stop"},
	}, nil)}
}

func countDurableEvents(t *testing.T, store *state.Store, sessionID, eventType string) int {
	t.Helper()
	count := 0
	for _, event := range allEvents(t, store, sessionID) {
		if event.Type == eventType {
			count++
		}
	}
	return count
}

func assertSingleTerminals(t *testing.T, store *state.Store, sessionID string, summary *toolFactSummary) {
	t.Helper()
	ctx := context.Background()
	open, err := store.OpenToolCalls(ctx, sessionID)
	if err != nil || len(open) != 0 {
		t.Fatalf("open tool calls = %+v, %v; want none", open, err)
	}
	if len(summary.terminals) != len(summary.called) {
		t.Errorf("terminal count = %d for %d called, want equal", len(summary.terminals), len(summary.called))
	}
	for _, called := range summary.called {
		if got := len(summary.terminals[called.ToolCallID]); got != 1 {
			t.Errorf("call %s terminals = %d, want exactly 1", called.ToolCallID, got)
		}
	}
}

// Invariant: a bare user permission reject (Permission.DeclinedError in V2)
// interrupts the assistant and execution through the existing interrupt path,
// never opens another model Step, resets rather than consumes the inbox item,
// and holds queued work until an explicit resume. After resume both items run
// exactly once.
func TestBarePermissionRejectInterruptsAndHoldsInbox(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	asked := make(chan string, 4)
	gate := permission.NewGate(permission.Options{
		Config: permission.Config{Base: []permission.Rule{}},
		Publish: func(eventType, _, _ string, data protocol.EventData) {
			if eventType == protocol.EventPermissionAsked {
				asked <- data.(*protocol.PermissionAskedData).Request.ID
			}
		},
	})

	var guardedRun atomic.Int32
	model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
		if call == 0 {
			return oneToolStream("guarded", "prov-reject")
		}
		return textOnlyStream("completed after resume")
	}}
	runtime := startDeclineRuntime(t, store, model, []tool.Tool{
		guardedPlan(func(context.Context) (*tool.Result, error) {
			guardedRun.Add(1)
			return &tool.Result{}, nil
		}),
	}, gate, nil)

	promptSession(t, store, runtime, session, "first prompt")
	if _, _, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "queued prompt", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt queued: %v", err)
	}

	requestID := recvControlValue(t, asked, "permission ask")
	if _, err := gate.Reply(ctx, session.ID, requestID, permission.DecisionReject, "", "tester"); err != nil {
		t.Fatalf("Reply reject: %v", err)
	}

	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusInterrupted || execution.Reason != protocol.InterruptReasonUser {
		t.Fatalf("execution = %+v, want interrupted/user", execution)
	}
	if model.calls() != 1 || guardedRun.Load() != 0 {
		t.Fatalf("model calls = %d, guarded Run = %d; want 1 and 0 (no next Step, no side effect)", model.calls(), guardedRun.Load())
	}
	sessionNow, err := store.GetSession(ctx, session.ID)
	if err != nil || !sessionNow.InboxPaused || sessionNow.InboxPauseReason != protocol.InboxPauseStopped {
		t.Fatalf("session inbox pause = %+v, %v; want paused/stopped", sessionNow, err)
	}
	// ZCode user stop consumes the declining turn's item (never re-queued);
	// only the other queued item stays pending under the stopped pause.
	items, err := store.ListPendingItems(ctx, session.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("pending items = %+v, %v; want only the queued item kept pending", items, err)
	}
	if countDurableEvents(t, store, session.ID, protocol.EventInboxConsumed) != 1 ||
		countDurableEvents(t, store, session.ID, protocol.EventInboxReset) != 0 ||
		countDurableEvents(t, store, session.ID, protocol.EventExecutionInterrupted) != 1 ||
		countDurableEvents(t, store, session.ID, protocol.EventMessageCompleted) != 1 {
		t.Fatalf("unexpected lifecycle facts: %+v", summarizeToolEvents(t, allEvents(t, store, session.ID)))
	}

	summary := summarizeToolEvents(t, allEvents(t, store, session.ID))
	if len(summary.called) != 1 || summary.endedCount != 1 || len(summary.startSeqs[1]) != 1 ||
		len(summary.failTypes[summary.called[0].ToolCallID]) != 1 ||
		summary.failTypes[summary.called[0].ToolCallID][0] != "aborted" {
		t.Fatalf("summary = %+v, want one called with one aborted terminal inside step 1", summary)
	}
	assertSingleTerminals(t, store, session.ID, summary)
	if summary.startSeqs[1][0] > summary.calledSeq[0] ||
		summary.calledSeq[0] >= summary.terminals[summary.called[0].ToolCallID][0] ||
		summary.terminals[summary.called[0].ToolCallID][0] >= summary.endSeqs[1][0] {
		t.Errorf("step facts out of order: %+v", summary)
	}

	// Explicit resume lets only the retained queued item run once more.
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	if err := store.ResumeInbox(ctx, session.ID); err != nil {
		t.Fatalf("ResumeInbox: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	receiveEvent(t, sub, func(event state.Event) bool { return event.Type == protocol.EventInboxConsumed })
	deadline := time.Now().Add(5 * time.Second)
	for {
		remaining, listErr := store.ListPendingItems(ctx, session.ID)
		if listErr == nil && len(remaining) == 0 && model.calls() == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after resume pending = %v, model calls = %d; want 0 pending and 2 model calls (original never re-run)",
				remaining, model.calls())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if countDurableEvents(t, store, session.ID, protocol.EventInboxDelivered) != 2 {
		t.Fatalf("inbox.delivered count = %d, want 2 (original once, queued once)", countDurableEvents(t, store, session.ID, protocol.EventInboxDelivered))
	}
}

// Invariant: V2 non-interrupting permission failures (feedback reject =
// CorrectedError, rule deny = BlockedError, policy deny) and ordinary Tool.Error
// write model-facing tool.failed results and continue to a second Step.
func TestNonControlDenialsAndToolErrorContinueToNextStep(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cases := []struct {
		name         string
		cfg          permission.Config
		replyMessage *string
		toolError    bool
		wantType     string
		wantText     string
	}{
		{
			name:         "feedback reject maps to CorrectedError feedback",
			cfg:          permission.Config{Base: []permission.Rule{}},
			replyMessage: ptrString("use the staging branch"),
			wantType:     "permission_rejected",
			wantText:     "use the staging branch",
		},
		{
			name:     "rule deny maps to BlockedError model feedback",
			cfg:      permission.Config{Base: []permission.Rule{{Action: "guarded", Resource: "*", Effect: permission.Deny}}},
			wantType: "permission_denied",
		},
		{
			name: "policy deny stays policy_denied model feedback",
			cfg: permission.Config{
				Base:     []permission.Rule{{Action: "guarded", Resource: "*", Effect: permission.Allow}},
				Policies: []permission.Policy{{Action: permission.PolicyActionToolUse, Resource: "guarded:*", Effect: permission.Deny}},
			},
			wantType: "policy_denied",
		},
		{
			name:      "ordinary Tool.Error continues",
			cfg:       permission.Config{Base: []permission.Rule{{Action: "guarded", Resource: "*", Effect: permission.Allow}}},
			toolError: true,
			wantType:  "boom",
			wantText:  "try a different command",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, session := newCompactionSession(t)
			asked := make(chan string, 4)
			gate := permission.NewGate(permission.Options{
				Config: tc.cfg,
				Publish: func(eventType, _, _ string, data protocol.EventData) {
					if eventType == protocol.EventPermissionAsked {
						asked <- data.(*protocol.PermissionAskedData).Request.ID
					}
				},
			})
			model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
				if call == 0 {
					return oneToolStream("guarded", "prov-1")
				}
				return textOnlyStream("recovered")
			}}
			toolItem := guardedPlan(func(context.Context) (*tool.Result, error) {
				return nil, &tool.Error{Type: "boom", Message: "try a different command"}
			})
			runtime := startDeclineRuntime(t, store, model, []tool.Tool{toolItem}, gate, nil)
			promptSession(t, store, runtime, session, "try")

			if tc.replyMessage != nil {
				requestID := recvControlValue(t, asked, "permission ask for feedback reject")
				if _, err := gate.Reply(ctx, session.ID, requestID, permission.DecisionReject, *tc.replyMessage, "tester"); err != nil {
					t.Fatalf("Reply: %v", err)
				}
			}

			execution := waitTerminalExecution(t, store, session.ID)
			if execution.Status != protocol.ExecutionStatusSucceeded {
				t.Fatalf("execution = %+v, want succeeded", execution)
			}
			if model.calls() != 2 {
				t.Fatalf("model calls = %d, want 2", model.calls())
			}
			exchanges, err := store.ToolExchanges(ctx, session.ID)
			if err != nil || len(exchanges) != 1 {
				t.Fatalf("exchanges = %+v, %v; want 1", exchanges, err)
			}
			ex := exchanges[0]
			if ex.Status != "error" || ex.Error == nil || ex.Error.Type != tc.wantType {
				t.Fatalf("exchange = %+v, want error type %s", ex, tc.wantType)
			}
			if tc.wantText != "" {
				_, results := assistantToolExchangeMessages(t, model.request(1))
				if len(results) != 1 {
					t.Fatalf("next step tool results = %d, want 1", len(results))
				}
				if tc.toolError && results[0].Text != tc.wantText {
					t.Errorf("next step tool text = %q, want %q", results[0].Text, tc.wantText)
				}
				if !tc.toolError && !strings.Contains(results[0].Text, tc.wantText) {
					t.Errorf("next step tool text = %q, want substring %q", results[0].Text, tc.wantText)
				}
			}
			summary := summarizeToolEvents(t, allEvents(t, store, session.ID))
			if len(summary.terminals[ex.ToolCallID]) != 1 || summary.endedCount != 2 {
				t.Errorf("summary = %+v, want one terminal and two clean steps", summary)
			}
		})
	}
}

func ptrString(value string) *string { return &value }

// Invariant: a bare question dismissal (QuestionTool.CancelledError) interrupts
// the step and execution; a dismissal with a note is a question_dismissed
// model-facing failure and runs a second Step.
func TestQuestionDismissalV2ControlVsFeedback(t *testing.T) {
	t.Parallel()

	const questionInputJSON = `{"questions":[{"header":"DB","question":"Which database?","options":[{"label":"Postgres"}]}]}`
	cases := []struct {
		name       string
		note       string
		wantStatus protocol.ExecutionStatus
		wantFail   string
		wantCalls  int
	}{
		{
			name:       "bare dismissal interrupts",
			note:       "",
			wantStatus: protocol.ExecutionStatusInterrupted,
			wantFail:   "aborted",
			wantCalls:  1,
		},
		{
			name:       "dismissal with note continues",
			note:       "not right now",
			wantStatus: protocol.ExecutionStatusSucceeded,
			wantFail:   "question_dismissed",
			wantCalls:  2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store, session := newCompactionSession(t)
			asked := make(chan string, 2)
			broker := question.NewBroker(question.Options{
				Publish: func(eventType, _, _ string, data protocol.EventData) {
					if eventType == protocol.EventQuestionAsked {
						asked <- data.(*protocol.QuestionAskedData).Question.ID
					}
				},
			})
			model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
				if call == 0 {
					return &scriptedStream{next: eventSequence([]provider.Event{
						&provider.ToolCalls{Calls: []provider.ToolCall{{ID: "prov-q", Name: "question", Input: questionInputJSON}}},
						&provider.Finish{Reason: "tool_calls"},
					}, nil)}
				}
				return textOnlyStream("continued after note")
			}}
			runtime := startDeclineRuntime(t, store, model, []tool.Tool{&tool.Question{}}, nil, broker)
			promptSession(t, store, runtime, session, "ask me")

			questionID := recvControlValue(t, asked, "question asked")
			if _, err := broker.Reply(ctx, session.ID, questionID, nil, true, tc.note, "tester"); err != nil {
				t.Fatalf("Reply question: %v", err)
			}

			execution := waitTerminalExecution(t, store, session.ID)
			if execution.Status != tc.wantStatus || model.calls() != tc.wantCalls {
				t.Fatalf("execution = %+v, model calls = %d; want status %s and %d calls",
					execution, model.calls(), tc.wantStatus, tc.wantCalls)
			}
			if len(broker.Pending(session.ID)) != 0 {
				t.Errorf("broker still has pending questions after reply")
			}
			summary := summarizeToolEvents(t, allEvents(t, store, session.ID))
			if len(summary.called) != 1 || len(summary.terminals[summary.called[0].ToolCallID]) != 1 ||
				len(summary.failTypes[summary.called[0].ToolCallID]) != 1 ||
				summary.failTypes[summary.called[0].ToolCallID][0] != tc.wantFail {
				t.Fatalf("summary = %+v, want one %s failure", summary, tc.wantFail)
			}
			assertSingleTerminals(t, store, session.ID, summary)
			if tc.wantStatus == protocol.ExecutionStatusInterrupted {
				if summary.endedCount != 1 || countDurableEvents(t, store, session.ID, protocol.EventInboxConsumed) != 1 ||
					countDurableEvents(t, store, session.ID, protocol.EventInboxReset) != 0 ||
					countDurableEvents(t, store, session.ID, protocol.EventExecutionInterrupted) != 1 {
					t.Errorf("bare dismissal did not follow interrupt path: %+v", summary)
				}
			} else {
				_, results := assistantToolExchangeMessages(t, model.request(1))
				if len(results) != 1 || !strings.Contains(results[0].Text, tc.note) {
					t.Errorf("next step results = %+v, want note %q fed back", results, tc.note)
				}
			}
		})
	}
}

// Invariant: a bare permission reject cancels the open provider stream and
// two still-blocked sibling tools, keeps an already-completed sibling's result,
// and gives every started tool.called exactly one terminal fact before step.ended.
func TestControlDeclineCancelsBlockingSiblingsKeepsCompleted(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	allowReject := make(chan struct{})
	streamParked := make(chan struct{})
	streamCanceled := make(chan struct{})
	entered := make(chan string, 2)

	gate := ctxGate(func(ctx context.Context, req permission.Request) error {
		if req.Tool != "guarded" {
			return nil
		}
		select {
		case <-allowReject:
			return &permission.RejectedError{}
		case <-ctx.Done():
			return ctx.Err()
		}
	})

	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
			switch index {
			case 0:
				return &provider.ToolCalls{Calls: []provider.ToolCall{
					{ID: "p-guard", Name: "guarded", Input: `{}`},
					{ID: "p-a", Name: "blocker", Input: `{"slot":"a"}`},
					{ID: "p-b", Name: "blocker", Input: `{"slot":"b"}`},
					{ID: "p-fast", Name: "fast", Input: `{}`},
				}}, nil
			default:
				close(streamParked)
				<-ctx.Done()
				close(streamCanceled)
				return nil, ctx.Err()
			}
		}}
	}}

	blocker := &planTool{name: "blocker", prepare: func(input json.RawMessage) (*tool.Plan, error) {
		var parsed struct{ Slot string }
		_ = json.Unmarshal(input, &parsed)
		return &tool.Plan{Run: func(ctx context.Context) (*tool.Result, error) {
			entered <- parsed.Slot
			<-ctx.Done()
			return nil, ctx.Err()
		}}, nil
	}}
	fast := &planTool{name: "fast", prepare: func(json.RawMessage) (*tool.Plan, error) {
		return &tool.Plan{Run: func(context.Context) (*tool.Result, error) {
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "finished early"}}}, nil
		}}, nil
	}}
	guarded := guardedPlan(func(context.Context) (*tool.Result, error) {
		t.Error("guarded Run ran after bare permission reject")
		return &tool.Result{}, nil
	})

	runtime := startDeclineRuntime(t, store, model, []tool.Tool{guarded, blocker, fast}, gate, nil)
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	promptSession(t, store, runtime, session, "parallel calls")

	slots := map[string]bool{receiveString(t, entered, "blocker 1"): true, receiveString(t, entered, "blocker 2"): true}
	if len(slots) != 2 {
		t.Fatalf("blocker slots = %v, want both a and b entered", slots)
	}
	waitSignal(t, streamParked, "provider stream parked after ToolCalls")

	exchanges, err := store.ToolExchanges(ctx, session.ID)
	if err != nil || len(exchanges) != 4 {
		t.Fatalf("exchanges = %+v, %v; want 4 durable called facts", exchanges, err)
	}
	ids := map[string]string{}
	var fastID string
	for _, ex := range exchanges {
		ids[ex.ProviderCallID] = ex.ToolCallID
		if ex.ProviderCallID == "p-fast" {
			fastID = ex.ToolCallID
		}
	}
	waitToolSuccessID(t, sub, fastID)
	close(allowReject)
	waitSignal(t, streamCanceled, "stream reader canceled by control decline")

	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusInterrupted || model.calls() != 1 {
		t.Fatalf("execution = %+v, model calls = %d; want interrupted and 1 call", execution, model.calls())
	}
	summary := summarizeToolEvents(t, allEvents(t, store, session.ID))
	assertSingleTerminals(t, store, session.ID, summary)
	if summary.endedCount != 1 || len(summary.endSeqs[1]) != 1 || len(summary.startSeqs[2]) != 0 {
		t.Fatalf("step boundaries = %+v, want only step 1 start/end", summary)
	}
	if got := summary.terminals[ids["p-fast"]]; len(got) != 1 || len(summary.failTypes[ids["p-fast"]]) != 0 {
		t.Errorf("fast completed call lost its success: terminals=%v failures=%v", got, summary.failTypes[ids["p-fast"]])
	}
	for _, provID := range []string{"p-guard", "p-a", "p-b"} {
		id := ids[provID]
		if types := summary.failTypes[id]; len(types) != 1 || types[0] != "aborted" {
			t.Errorf("call %s failure types = %v, want one aborted", provID, types)
		}
		termSeq := summary.terminals[id][0]
		if !strictlyAscending(summary.startSeqs[1][0], termSeq, summary.endSeqs[1][0]) {
			t.Errorf("terminal %d outside step boundaries", termSeq)
		}
	}
}

// Invariant: when sibling completions race a control decline, terminal writes
// still happen once per called fact, with no goroutine leak, no race, and no
// next Step.
func TestControlDeclineRacingCompletionsExactlyOnce(t *testing.T) {
	for i := 0; i < 16; i++ {
		t.Run(fmt.Sprintf("race-%d", i), func(t *testing.T) {
			t.Parallel()

			const racers = 4
			var entered atomic.Int32
			allEntered := make(chan struct{})
			fire := make(chan struct{})
			gate := ctxGate(func(ctx context.Context, req permission.Request) error {
				if req.Tool != "guarded" {
					return nil
				}
				select {
				case <-allEntered:
					return &permission.RejectedError{}
				case <-ctx.Done():
					return ctx.Err()
				}
			})

			model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
				return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
					if index == 0 {
						return &provider.ToolCalls{Calls: []provider.ToolCall{
							{ID: "decliner", Name: "guarded", Input: `{}`},
							{ID: "r0", Name: "racer", Input: `{"i":0}`},
							{ID: "r1", Name: "racer", Input: `{"i":1}`},
							{ID: "r2", Name: "racer", Input: `{"i":2}`},
							{ID: "r3", Name: "racer", Input: `{"i":3}`},
						}}, nil
					}
					<-ctx.Done()
					return nil, ctx.Err()
				}}
			}}

			racer := &planTool{name: "racer", prepare: func(input json.RawMessage) (*tool.Plan, error) {
				var parsed struct{ I int }
				_ = json.Unmarshal(input, &parsed)
				return &tool.Plan{Run: func(ctx context.Context) (*tool.Result, error) {
					if entered.Add(1) == racers {
						close(allEntered)
					}
					select {
					case <-fire:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					runtime.Gosched()
					if parsed.I%2 == 1 {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "ok"}}}, nil
				}}, nil
			}}
			store, session := newCompactionSession(t)
			runtime := startDeclineRuntime(t, store, model, []tool.Tool{guardedPlan(func(context.Context) (*tool.Result, error) {
				return &tool.Result{}, nil
			}), racer}, gate, nil)
			promptSession(t, store, runtime, session, "race")
			waitSignal(t, allEntered, "all racers entered Run")
			close(fire)

			execution := waitTerminalExecution(t, store, session.ID)
			if execution.Status != protocol.ExecutionStatusInterrupted || model.calls() != 1 {
				t.Fatalf("iteration %d execution = %+v, model calls = %d; want interrupted and 1", i, execution, model.calls())
			}
			summary := summarizeToolEvents(t, allEvents(t, store, session.ID))
			if len(summary.called) != 5 || summary.endedCount != 1 {
				t.Fatalf("iteration %d summary = %+v, want 5 called and 1 step.ended", i, summary)
			}
			assertSingleTerminals(t, store, session.ID, summary)
		})
	}
}
