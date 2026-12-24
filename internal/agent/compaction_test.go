package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// compactionHeadings is the fixed summary shape a scripted compaction agent
// returns.
var compactionHeadings = []string{
	"Objective", "Requirements", "Decisions", "Work State", "Next Move",
	"Relevant Files", "Important Context", "Active Skills", "Background Work",
}

// summaryWithHeadings builds a valid summary whose Objective carries body.
func summaryWithHeadings(body string) string {
	var summary strings.Builder
	summary.WriteString("# Session summary\n\n")
	for _, heading := range compactionHeadings {
		summary.WriteString("## " + heading + "\n")
		switch heading {
		case "Objective":
			if body == "" {
				summary.WriteString("None.\n\n")
			} else {
				summary.WriteString(body + "\n\n")
			}
		default:
			summary.WriteString("None.\n\n")
		}
	}
	return summary.String()
}

// newCompactionSession opens a store and creates one session in it.
func newCompactionSession(t *testing.T) (*state.Store, *state.Session) {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return store, session
}

// seedCompactionTurn records one finished user/assistant exchange and consumes
// its inbox item, so a later run sees only newly admitted prompts.
func seedCompactionTurn(t *testing.T, store *state.Store, sessionID, userText, answerText string) (userID, assistantID string) {
	t.Helper()
	ctx := context.Background()
	message, item, err := store.AdmitPrompt(ctx, sessionID,
		state.Prompt{Text: userText, Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	assistantID = protocol.NewID(protocol.PrefixMessage)
	if _, err := store.AppendBatch(ctx, sessionID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: assistantID, Step: 1}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{MessageID: assistantID, Text: answerText}),
		eventInput(t, protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: item.ID}),
	); err != nil {
		t.Fatalf("AppendBatch turn: %v", err)
	}
	return message.ID, assistantID
}

// startCompactionRuntime starts a runtime with no tools, so the token estimate
// depends only on the conversation.
func startCompactionRuntime(t *testing.T, store *state.Store, models provider.Provider, tweak func(*agent.Options)) *agent.Runtime {
	t.Helper()
	opts := agent.Options{
		Provider:   models,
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

// promptAndWait admits a prompt, wakes the session, and waits for its terminal
// execution.
func promptAndWait(t *testing.T, store *state.Store, runtime *agent.Runtime, session *state.Session, text string) *state.Execution {
	t.Helper()
	ctx := context.Background()
	if _, _, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: text, Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	return waitTerminalExecution(t, store, session.ID)
}

func TestManualCompactionKeepsAUserBoundaryAndFeedsTheNextRequest(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	_, firstAnswer := seedCompactionTurn(t, store, session.ID, "first question", "first answer")
	secondUser, _ := seedCompactionTurn(t, store, session.ID, "second question", "second answer")

	summary := summaryWithHeadings("Keep the parser deterministic.")
	models := fake.New(
		fake.Step{Deltas: []string{summary}},
		fake.Step{Deltas: []string{"third answer"}},
	)
	runtime := startCompactionRuntime(t, store, models, func(opts *agent.Options) {
		opts.CompactionKeepTokens = 5
	})

	record, err := runtime.CompactSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	if record.Trigger != protocol.CompactionTriggerManual || record.Agent != agent.CompactionAgentID {
		t.Errorf("record trigger/agent = %s/%s, want manual/%s", record.Trigger, record.Agent, agent.CompactionAgentID)
	}
	if record.FirstKeptMessageID != secondUser || record.SummarizedThroughMessageID != firstAnswer {
		t.Errorf("boundary = %s..%s, want the second user turn after the first answer",
			record.SummarizedThroughMessageID, record.FirstKeptMessageID)
	}
	if record.Summary != strings.TrimSpace(summary) || record.BeforeTokens == 0 || record.AfterTokens == 0 {
		t.Errorf("record = %+v, want the generated summary and token estimates", *record)
	}

	requests := models.Requests()
	if len(requests) != 1 {
		t.Fatalf("summary requests = %d, want 1", len(requests))
	}
	if len(requests[0].Tools) != 0 {
		t.Errorf("summary request carried %d tools, want a no-tool agent", len(requests[0].Tools))
	}
	if len(requests[0].Messages) != 1 || !strings.Contains(requests[0].Messages[0].Text, "Objective") {
		t.Errorf("summary request = %+v, want one instruction message naming the headings", requests[0].Messages)
	}
	if strings.Contains(requests[0].Messages[0].Text, "second question") {
		t.Error("the summary request included a message after the kept boundary")
	}

	execution := promptAndWait(t, store, runtime, session, "third question")
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", *execution)
	}

	requests = models.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want the summary and the turn", len(requests))
	}
	next := requests[1].Messages
	if len(next) != 4 {
		t.Fatalf("next request = %+v, want summary, the kept turn, and the new prompt", next)
	}
	if next[0].Role != provider.RoleUser || !strings.Contains(next[0].Text, record.Summary) {
		t.Errorf("first request message = %+v, want the durable summary", next[0])
	}
	if next[1].Text != "second question" || next[2].Text != "second answer" {
		t.Errorf("kept window = %+v/%+v, want the second turn", next[1], next[2])
	}
	if next[3].Text != "third question" {
		t.Errorf("newest message = %q, want the new prompt", next[3].Text)
	}
	for _, message := range next {
		if strings.Contains(message.Text, "first question") || strings.Contains(message.Text, "first answer") {
			t.Errorf("request still carries replaced text: %q", message.Text)
		}
	}
}

// A short conversation that fits the keep budget still compacts manually:
// the newest exchange is kept and everything older is summarized.
func TestManualCompactionWorksWhenConversationFitsTheKeepBudget(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	_, firstAnswer := seedCompactionTurn(t, store, session.ID, "first question", "first answer")
	secondUser, _ := seedCompactionTurn(t, store, session.ID, "second question", "second answer")

	summary := summaryWithHeadings("Keep the parser deterministic.")
	models := fake.New(fake.Step{Deltas: []string{summary}})
	runtime := startCompactionRuntime(t, store, models, nil)

	record, err := runtime.CompactSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	if record.FirstKeptMessageID != secondUser || record.SummarizedThroughMessageID != firstAnswer {
		t.Errorf("boundary = %s..%s, want the newest exchange kept after the first answer",
			record.SummarizedThroughMessageID, record.FirstKeptMessageID)
	}
	if record.Summary != strings.TrimSpace(summary) {
		t.Errorf("summary = %q, want the generated summary", record.Summary)
	}
}

// Manual compaction announces its running state through the transient
// session.compacting event and clears it when the summary finishes, so every
// client can render the in-progress divider.
func TestManualCompactionPublishesTransientRunningStatus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	seedCompactionTurn(t, store, session.ID, "first question", "first answer")
	seedCompactionTurn(t, store, session.ID, "second question", "second answer")
	models := fake.New(fake.Step{Deltas: []string{summaryWithHeadings("Running status.")}})
	runtime := startCompactionRuntime(t, store, models, nil)

	sub := store.SubscribeSession(session.ID)
	t.Cleanup(sub.Close)
	if _, err := runtime.CompactSession(ctx, session.ID); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}

	var active []bool
	var triggers []protocol.CompactionTrigger
	recvCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for len(active) < 2 {
		event, ok := sub.Recv(recvCtx)
		if !ok {
			t.Fatalf("compacting statuses = %v, want start and stop (ctx=%v)", active, recvCtx.Err())
		}
		if event.Type != protocol.EventSessionCompacting {
			continue
		}
		var payload protocol.SessionCompactingData
		if err := json.Unmarshal(event.Data, &payload); err != nil {
			t.Fatalf("decode session.compacting: %v", err)
		}
		active = append(active, payload.Active)
		triggers = append(triggers, payload.Trigger)
	}
	if !active[0] || active[1] {
		t.Errorf("active sequence = %v, want [true false]", active)
	}
	if triggers[0] != protocol.CompactionTriggerManual {
		t.Errorf("trigger = %s, want manual", triggers[0])
	}
}

func TestCompactionRetriesOnceForMissingHeadingsThenFailsClosed(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	seedCompactionTurn(t, store, session.ID, "first question", "first answer")
	seedCompactionTurn(t, store, session.ID, "second question", "second answer")

	models := fake.New(
		fake.Step{Deltas: []string{"## Objective\nOnly one section."}},
		fake.Step{Deltas: []string{"Still not the required shape."}},
	)
	runtime := startCompactionRuntime(t, store, models, func(opts *agent.Options) {
		opts.CompactionKeepTokens = 5
	})

	if _, err := runtime.CompactSession(ctx, session.ID); !errors.Is(err, agent.ErrSummaryIncomplete) {
		t.Fatalf("CompactSession = %v, want ErrSummaryIncomplete", err)
	}
	if calls := models.Calls(); calls != 2 {
		t.Errorf("summary requests = %d, want the one retry", calls)
	}
	requests := models.Requests()
	if len(requests) != 2 || len(requests[1].Messages) != 3 {
		t.Fatalf("retry request = %+v, want the transcript plus the correction", requests)
	}
	if !strings.Contains(requests[1].Messages[2].Text, "missing required headings") {
		t.Errorf("correction = %q, want the missing headings named", requests[1].Messages[2].Text)
	}
	if _, err := store.LatestCompaction(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("LatestCompaction = %v, want no durable record after a failed summary", err)
	}
}

func TestMissingHeadingsRecoversOnTheSingleRetry(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	seedCompactionTurn(t, store, session.ID, "first question", "first answer")
	secondUser, _ := seedCompactionTurn(t, store, session.ID, "second question", "second answer")

	summary := summaryWithHeadings("Retry worked.")
	models := fake.New(
		fake.Step{Deltas: []string{"## Objective\nOnly one section."}},
		fake.Step{Deltas: []string{summary}},
	)
	runtime := startCompactionRuntime(t, store, models, func(opts *agent.Options) {
		opts.CompactionKeepTokens = 5
	})

	record, err := runtime.CompactSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	if record.Summary != strings.TrimSpace(summary) || record.FirstKeptMessageID != secondUser {
		t.Errorf("record = %+v, want the retried summary at the same boundary", *record)
	}
}

func TestAutomaticCompactionRunsAtTheCeiling(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	longAnswer := strings.Repeat("context ", 5_000) // 40,000 bytes, about 10,000 tokens
	_, a1 := seedCompactionTurn(t, store, session.ID, "first question", longAnswer)

	summary := summaryWithHeadings("Automatic compaction.")
	models := fake.New(
		fake.Step{Deltas: []string{summary}},
		fake.Step{Deltas: []string{"answer"}},
	)
	runtime := startCompactionRuntime(t, store, models, func(opts *agent.Options) {
		opts.ContextWindow = 5_000
		opts.CompactionReserveTokens = 500
		opts.CompactionKeepTokens = 100
	})

	execution := promptAndWait(t, store, runtime, session, "new question")
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", *execution)
	}
	record, err := store.LatestCompaction(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("LatestCompaction: %v", err)
	}
	if record.Trigger != protocol.CompactionTriggerAuto {
		t.Errorf("trigger = %s, want auto", record.Trigger)
	}
	if record.SummarizedThroughMessageID != a1 {
		t.Errorf("summarized through = %s, want the large turn %s", record.SummarizedThroughMessageID, a1)
	}
	if record.FirstKeptMessageID != mustNewestUser(t, store, session.ID) {
		t.Errorf("first kept = %s, want the newest user prompt", record.FirstKeptMessageID)
	}

	requests := models.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want the summary then the turn", len(requests))
	}
	next := requests[1].Messages
	if len(next) != 2 || !strings.Contains(next[0].Text, record.Summary) || next[1].Text != "new question" {
		t.Errorf("turn request = %+v, want the summary and the new prompt only", next)
	}
}

func TestPreOutputOverflowCompactsAndRetriesOnce(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	seedCompactionTurn(t, store, session.ID, "first question", "first answer")
	seedCompactionTurn(t, store, session.ID, "second question", "second answer")

	summary := summaryWithHeadings("Overflow recovery.")
	models := fake.New(
		fake.Step{Err: &provider.Error{Code: provider.CodeContextOverflow, Message: "too long"}},
		fake.Step{Deltas: []string{summary}},
		fake.Step{Deltas: []string{"recovered"}},
	)
	runtime := startCompactionRuntime(t, store, models, func(opts *agent.Options) {
		opts.CompactionKeepTokens = 5
	})

	execution := promptAndWait(t, store, runtime, session, "third question")
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want the overflow to be recovered", *execution)
	}
	record, err := store.LatestCompaction(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("LatestCompaction: %v", err)
	}
	if record.Trigger != protocol.CompactionTriggerOverflow {
		t.Errorf("trigger = %s, want overflow", record.Trigger)
	}
	if record.FirstKeptMessageID != mustNewestUser(t, store, session.ID) {
		t.Errorf("first kept = %s, want the newest user prompt", record.FirstKeptMessageID)
	}
	if models.Calls() != 3 {
		t.Errorf("provider calls = %d, want the overflow, the summary, and the retry", models.Calls())
	}
}

func TestSecondPreOutputOverflowFailsContextOverflow(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	seedCompactionTurn(t, store, session.ID, "first question", "first answer")
	seedCompactionTurn(t, store, session.ID, "second question", "second answer")

	models := fake.New(
		fake.Step{Err: &provider.Error{Code: provider.CodeContextOverflow, Message: "too long"}},
		fake.Step{Deltas: []string{summaryWithHeadings("Overflow recovery.")}},
		fake.Step{Err: &provider.Error{Code: provider.CodeContextOverflow, Message: "still too long"}},
	)
	runtime := startCompactionRuntime(t, store, models, func(opts *agent.Options) {
		opts.CompactionKeepTokens = 5
	})

	execution := promptAndWait(t, store, runtime, session, "third question")
	if execution.Status != protocol.ExecutionStatusFailed || execution.Code != provider.CodeContextOverflow {
		t.Fatalf("execution = %+v, want a failed context_overflow", *execution)
	}
	if models.Calls() != 3 {
		t.Errorf("provider calls = %d, want exactly one compaction retry", models.Calls())
	}
	compactions, err := store.ListCompactions(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListCompactions: %v", err)
	}
	if len(compactions) != 1 {
		t.Errorf("compactions = %d, want one before failing closed", len(compactions))
	}
}

func TestSecondCompactionCarriesThePreviousSummary(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	seedCompactionTurn(t, store, session.ID, "first question", "first answer")
	seedCompactionTurn(t, store, session.ID, "second question", "second answer")

	firstSummary := summaryWithHeadings("First summary.")
	secondSummary := summaryWithHeadings("Second summary.")
	models := fake.New(
		fake.Step{Deltas: []string{firstSummary}},
		fake.Step{Deltas: []string{"third answer"}},
		fake.Step{Deltas: []string{secondSummary}},
	)
	runtime := startCompactionRuntime(t, store, models, func(opts *agent.Options) {
		opts.CompactionKeepTokens = 5
	})

	if _, err := runtime.CompactSession(ctx, session.ID); err != nil {
		t.Fatalf("first CompactSession: %v", err)
	}
	execution := promptAndWait(t, store, runtime, session, "third question")
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", *execution)
	}
	thirdUser := mustNewestUser(t, store, session.ID)
	record, err := runtime.CompactSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("second CompactSession: %v", err)
	}
	if record.FirstKeptMessageID != thirdUser {
		t.Errorf("second boundary = %s, want the third user message %s", record.FirstKeptMessageID, thirdUser)
	}

	requests := models.Requests()
	if len(requests) != 3 {
		t.Fatalf("provider requests = %d, want two summaries and the turn", len(requests))
	}
	prompt := requests[2].Messages[0].Text
	if !strings.Contains(prompt, strings.TrimSpace(firstSummary)) {
		t.Error("the second summary request did not carry the first summary")
	}
	if !strings.Contains(prompt, "second question") || strings.Contains(prompt, "third question") {
		t.Error("the second summary request did not absorb the newer completed turn only")
	}
}

func TestCompactionLandsInLaterStepsOfTheSameTurn(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	longAnswer := strings.Repeat("context ", 5_000)
	seedCompactionTurn(t, store, session.ID, "first question", longAnswer)

	summary := summaryWithHeadings("Compacted before the first step.")
	tools := tool.NewRuntime(tool.Options{Gate: allowAll{}})
	models := fake.New(
		fake.Step{Deltas: []string{summary}},
		fake.Step{Deltas: []string{"Updating."}, ToolCalls: []provider.ToolCall{{
			ID:    "call_1",
			Name:  "todo",
			Input: `{"todos":[{"content":"step","status":"in_progress"}]}`,
		}}},
		fake.Step{Deltas: []string{"finished"}},
	)
	opts := agent.Options{
		Provider:                models,
		Tools:                   tools,
		ContextWindow:           8_000,
		CompactionReserveTokens: 1_000,
		CompactionKeepTokens:    5,
		RetryDelay:              func(int) time.Duration { return time.Millisecond },
	}
	runtime := agent.New(store, opts)
	runtime.Start(context.Background())
	t.Cleanup(func() { _ = runtime.Shutdown(context.Background()) })

	execution := promptAndWait(t, store, runtime, session, "new question")
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", *execution)
	}
	requests := models.Requests()
	if len(requests) != 3 {
		t.Fatalf("provider requests = %d, want the summary, the tool step, and the answer", len(requests))
	}
	// The tool step compacted; the answer step must see the same summary, not
	// the stale pre-compaction history.
	for i := 1; i < len(requests); i++ {
		if !strings.Contains(requests[i].Messages[0].Text, strings.TrimSpace(summary)) {
			t.Errorf("step %d request starts with %+v, want the durable summary", i, requests[i].Messages[0])
		}
	}
}

func TestHeadingRetryIsSharedAcrossTranscriptChunks(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	long := strings.Repeat("word ", 800) // 4,000 bytes, about 1,000 tokens
	seedCompactionTurn(t, store, session.ID, long, long)
	seedCompactionTurn(t, store, session.ID, long, long)
	seedCompactionTurn(t, store, session.ID, "newest question", "newest answer")

	models := fake.New(
		fake.Step{Deltas: []string{"## Objective\nOnly one section."}},
		fake.Step{Deltas: []string{summaryWithHeadings("Retry worked.")}},
		fake.Step{Deltas: []string{"Still missing the headings."}},
	)
	runtime := startCompactionRuntime(t, store, models, func(opts *agent.Options) {
		opts.ContextWindow = 4_000
		opts.CompactionReserveTokens = 500
		opts.CompactionKeepTokens = 5
	})

	if _, err := runtime.CompactSession(ctx, session.ID); !errors.Is(err, agent.ErrSummaryIncomplete) {
		t.Fatalf("CompactSession = %v, want ErrSummaryIncomplete", err)
	}
	if calls := models.Calls(); calls != 3 {
		t.Errorf("summary requests = %d, want the failed first chunk, its retry, and no second retry", calls)
	}
}

// mustNewestUser returns the session's newest user message ID.
func mustNewestUser(t *testing.T, store *state.Store, sessionID string) string {
	t.Helper()
	messages, err := store.ListMessages(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == protocol.MessageRoleUser {
			return messages[i].ID
		}
	}
	t.Fatal("the session has no user message")
	return ""
}
