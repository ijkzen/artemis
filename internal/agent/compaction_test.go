package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/provider/registry"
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
	if len(requests[0].Messages) != 3 {
		t.Fatalf("summary request messages = %d, want older exchange plus trailing summary prompt", len(requests[0].Messages))
	}
	lastPrompt := requests[0].Messages[len(requests[0].Messages)-1]
	if lastPrompt.Role != provider.RoleUser || !strings.Contains(lastPrompt.Text, "## Work State") ||
		!strings.Contains(lastPrompt.Text, "### Completed") {
		t.Errorf("last summary message = %+v, want the V2 prompt", lastPrompt)
	}
	for _, msg := range requests[0].Messages[:len(requests[0].Messages)-1] {
		if strings.Contains(msg.Text, "second question") {
			t.Error("the summary request included a message after the kept boundary")
		}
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
	if len(next) != 2 {
		t.Fatalf("next request = %+v, want one checkpoint user message and the new prompt", next)
	}
	if next[0].Role != provider.RoleUser || !strings.Contains(next[0].Text, "<conversation-checkpoint>") ||
		!strings.Contains(next[0].Text, record.Summary) || !strings.Contains(next[0].Text, "[User]: second question") ||
		!strings.Contains(next[0].Text, "[Assistant]: second answer") {
		t.Errorf("checkpoint message = %+v, want summary and serialized recent", next[0])
	}
	if next[1].Text != "third question" {
		t.Errorf("newest message = %q, want the new prompt", next[1].Text)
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
		fake.Step{Deltas: []string{"No headings at all."}},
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
	if len(requests) != 2 || len(requests[1].Messages) != 4 {
		t.Fatalf("nudge request = %+v, want older messages, prompt, and one trailing nudge", requests)
	}
	last := requests[1].Messages[len(requests[1].Messages)-1]
	if last.Role != provider.RoleUser || !strings.Contains(last.Text, "exact section headings from the template") {
		t.Errorf("nudge = %q, want the upstream nudge", last.Text)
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
		fake.Step{Deltas: []string{"no headings here"}},
		fake.Step{Deltas: []string{summary}},
		fake.Step{Deltas: []string{"## Objective\nOne heading is enough."}},
	)
	runtime := startCompactionRuntime(t, store, models, func(opts *agent.Options) {
		opts.CompactionKeepTokens = 5
	})

	record, err := runtime.CompactSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	if record.Summary != strings.TrimSpace(summary) || record.FirstKeptMessageID != secondUser || models.Calls() != 2 {
		t.Errorf("record = %+v calls=%d, want the nudged summary", *record, models.Calls())
	}

	seedCompactionTurn(t, store, session.ID, "another later question", "later answer")
	accepted, err := runtime.CompactSession(ctx, session.ID)
	if err != nil || accepted.Summary != "## Objective\nOne heading is enough." || models.Calls() != 3 {
		t.Fatalf("single-heading summary = %+v err=%v calls=%d, want accepted without nudge", accepted, err, models.Calls())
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
	if len(next) != 1 || !strings.Contains(next[0].Text, "<conversation-checkpoint>") ||
		!strings.Contains(next[0].Text, record.Summary) || !strings.Contains(next[0].Text, "new question") {
		t.Errorf("turn request = %+v, want one checkpoint message containing summary and recent prompt", next)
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
	messages := requests[2].Messages
	var prompt strings.Builder
	for _, msg := range messages {
		prompt.WriteString(msg.Text)
		prompt.WriteByte('\n')
	}
	joined := prompt.String()
	if !strings.Contains(joined, strings.TrimSpace(firstSummary)) {
		t.Error("the second summary request did not carry the first summary")
	}
	if !strings.Contains(joined, "second question") {
		t.Error("second summary older history did not cover the previous checkpoint and its recent")
	}
	if !strings.Contains(record.Recent, "[User]: third question") {
		t.Errorf("second checkpoint recent = %q, want the newest third turn kept as recent", record.Recent)
	}
	lastText := messages[len(messages)-1].Text
	if !strings.Contains(lastText, "Update the existing checkpoint") {
		t.Error("second compaction did not use the update prompt")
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

func TestCompactionPromptAndNudgeInOneSummaryPass(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	long := strings.Repeat("word ", 800) // 4,000 bytes, about 1,000 tokens
	seedCompactionTurn(t, store, session.ID, long, long)
	seedCompactionTurn(t, store, session.ID, long, long)
	seedCompactionTurn(t, store, session.ID, "newest question", "newest answer")

	models := fake.New(
		fake.Step{Deltas: []string{"missing template"}},
		fake.Step{Deltas: []string{"Still missing the template."}},
	)
	runtime := startCompactionRuntime(t, store, models, func(opts *agent.Options) {
		opts.ContextWindow = 4_000
		opts.CompactionReserveTokens = 500
		opts.CompactionKeepTokens = 5
	})

	if _, err := runtime.CompactSession(ctx, session.ID); !errors.Is(err, agent.ErrSummaryIncomplete) {
		t.Fatalf("CompactSession = %v, want ErrSummaryIncomplete", err)
	}
	if calls := models.Calls(); calls != 2 {
		t.Errorf("summary requests = %d, want the initial reply and one nudge only", calls)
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

// TestNativeCompactionDeclarationsStillUseTextSummary proves end to end that a
// compaction:native declaration in provider or model config never triggers a
// Provider /compact request or compaction_trigger input item. Compaction still
// runs the hidden no-tool agent through the ordinary model endpoint and rebuilds
// later turns from its text summary (alignment #20).
func TestNativeCompactionDeclarationsStillUseTextSummary(t *testing.T) {
	t.Parallel()

	summary := summaryWithHeadings("Keep the native declaration inert.")
	var (
		mu     sync.Mutex
		paths  []string
		bodies []map[string]any
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		bodies = append(bodies, body)
		mu.Unlock()

		text := "third answer"
		if strings.Contains(string(raw), "You MUST summarize the conversation above") {
			text = summary
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		delta, _ := json.Marshal(map[string]any{"type": "response.output_text.delta", "delta": text})
		completed := `{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\n", delta, completed)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	t.Cleanup(server.Close)

	base := t.TempDir()
	configHome := filepath.Join(base, "config")
	home := filepath.Join(base, "home")
	if err := os.MkdirAll(configHome, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	doc := fmt.Sprintf(`{
		"providers": {
			"local": {
				"protocol": "openai-responses",
				"baseURL": %q,
				"auth": {"type": "none"},
				"compaction": {"type": "native"},
				"settings": {"compaction": {"type": "native"}},
				"models": {
					"gpt-test": {
						"compaction": {"type": "native"},
						"settings": {"compaction": {"type": "native"}}
					}
				}
			}
		}
	}`, server.URL)
	if err := os.WriteFile(filepath.Join(configHome, "artemis.json"), []byte(doc), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	configs := config.New(config.Options{ConfigHome: configHome, Home: home})
	defer configs.Close()

	service, err := catalog.New(catalog.Options{
		Dir:            filepath.Join(base, "state"),
		DisableRefresh: true,
		Config: func(context.Context, string) (*config.Resolved, error) {
			return configs.Global(), nil
		},
		Providers: func(context.Context, string) ([]catalog.Status, error) {
			return []catalog.Status{{
				ID: "local", Protocol: "openai-responses", BaseURL: server.URL, Available: true,
			}}, nil
		},
	})
	if err != nil {
		t.Fatalf("catalog.New: %v", err)
	}

	models := registry.New(registry.Options{
		Resolve: func(context.Context, string) (*config.Resolved, error) {
			return configs.Global(), nil
		},
		Getenv: func(string) string { return "" },
		Model: func(ctx context.Context, workspaceID, providerID, modelID, variant string) (registry.ModelConfig, error) {
			entry, resolvedVariant, err := service.Lookup(ctx, workspaceID, catalog.Reference{
				ProviderID: providerID, ModelID: modelID, Variant: variant,
			})
			if err != nil {
				return registry.ModelConfig{}, err
			}
			return registry.ModelConfig{
				WireID:   entry.WireID,
				Protocol: entry.Protocol,
				Options: provider.RequestOptions{
					ReasoningEffort:      resolvedVariant.Settings.ReasoningEffort,
					Temperature:          resolvedVariant.Settings.Temperature,
					TopP:                 resolvedVariant.Settings.TopP,
					Headers:              resolvedVariant.Settings.Headers,
					Body:                 resolvedVariant.Settings.Body,
					ThinkingBudgetTokens: resolvedVariant.Settings.ThinkingBudgetTokens,
				},
			}, nil
		},
	})

	store, session := newCompactionSession(t)
	seedCompactionTurn(t, store, session.ID, "first question", "first answer")
	seedCompactionTurn(t, store, session.ID, "second question", "second answer")

	ctx := context.Background()
	runtime := startCompactionRuntime(t, store, models, func(opts *agent.Options) {
		opts.Model = "local/gpt-test"
		opts.ModelForSession = func(context.Context, string) string { return "local/gpt-test" }
		opts.CompactionKeepTokens = 5
	})

	record, err := runtime.CompactSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("CompactSession with native declarations: %v", err)
	}
	if record.Summary != strings.TrimSpace(summary) || record.Agent != agent.CompactionAgentID {
		t.Fatalf("compaction record = %+v, want text summary from the compaction agent", record)
	}

	execution := promptAndWait(t, store, runtime, session, "third question")
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("post-compaction execution = %+v, want succeeded", *execution)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 2 {
		t.Fatalf("HTTP calls = %v, want exactly one summary call and one turn call", paths)
	}
	for i, path := range paths {
		if path != "/responses" {
			t.Errorf("request %d path = %q, want /responses (never a /compact endpoint)", i, path)
		}
	}
	requestTexts := make([]string, len(bodies))
	for index, body := range bodies {
		input, ok := body["input"].([]any)
		if !ok {
			t.Fatalf("request %d input = %T, want array", index, body["input"])
		}
		var texts []string
		for _, rawItem := range input {
			item, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			switch item["type"] {
			case "compaction", "compaction_trigger":
				t.Errorf("request %d carried opaque native compaction item %v", index, item["type"])
			}
			if parts, ok := item["content"].([]any); ok {
				for _, rawPart := range parts {
					if part, ok := rawPart.(map[string]any); ok {
						if text, ok := part["text"].(string); ok {
							texts = append(texts, text)
						}
					}
				}
			}
		}
		requestTexts[index] = strings.Join(texts, "\n")
	}
	if !strings.Contains(requestTexts[0], "You MUST summarize the conversation above") {
		t.Errorf("request 0 is not the text summary request: %s", requestTexts[0])
	}
	if _, hasTools := bodies[0]["tools"]; hasTools {
		t.Errorf("summary request advertised tools: %v", bodies[0]["tools"])
	}
	if !strings.Contains(requestTexts[1], "<conversation-checkpoint>") || !strings.Contains(requestTexts[1], strings.TrimSpace(summary)) {
		t.Errorf("post-compaction request did not start from the text summary: %s", requestTexts[1])
	}
}
