package question_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/question"
	"github.com/ijkzen/artemis/protocol"
)

// recorder captures published transient events.
type recorder struct {
	mu     sync.Mutex
	events []recorded
}

type recorded struct {
	eventType string
	sessionID string
	data      protocol.EventData
}

func (r *recorder) publish(eventType, sessionID, workspaceID string, data protocol.EventData) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, recorded{eventType: eventType, sessionID: sessionID, data: data})
}

func (r *recorder) count(eventType string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, event := range r.events {
		if event.eventType == eventType {
			n++
		}
	}
	return n
}

func (r *recorder) last(eventType string) protocol.EventData {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.events) - 1; i >= 0; i-- {
		if r.events[i].eventType == eventType {
			return r.events[i].data
		}
	}
	return nil
}

func newBroker(t *testing.T, opts question.Options) (*question.Broker, *recorder) {
	t.Helper()
	rec := &recorder{}
	opts.Publish = rec.publish
	return question.NewBroker(opts), rec
}

func prompt() []protocol.QuestionPromptData {
	return []protocol.QuestionPromptData{
		{
			Header:   "Database",
			Question: "Which database?",
			Options: []protocol.QuestionOptionData{
				{Label: "Postgres", Description: "managed"},
				{Label: "SQLite", Description: "embedded"},
			},
		},
		{
			Header:   "When",
			Question: "Migrate now?",
			Multiple: true,
			Options: []protocol.QuestionOptionData{
				{Label: "Now"},
				{Label: "Later"},
			},
		},
	}
}

// startAsk runs Ask in a goroutine and returns its result channel.
func startAsk(broker *question.Broker, ctx context.Context, req question.AskRequest) <-chan askResult {
	results := make(chan askResult, 1)
	go func() {
		reply, err := broker.Ask(ctx, req)
		results <- askResult{reply: reply, err: err}
	}()
	return results
}

// ask starts Ask in a goroutine and returns its pending request and result
// channel once it is visible.
func ask(t *testing.T, broker *question.Broker, ctx context.Context, req question.AskRequest) (*protocol.QuestionData, <-chan askResult) {
	t.Helper()
	results := startAsk(broker, ctx, req)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, pending := range broker.Pending(req.SessionID) {
			if pending.CallID == req.ToolCallID {
				return &pending, results
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("question %s never became pending", req.ToolCallID)
	return nil, nil
}

type askResult struct {
	reply *protocol.QuestionRepliedData
	err   error
}

func request(sessionID string) question.AskRequest {
	return question.AskRequest{
		SessionID:   sessionID,
		WorkspaceID: "ws_1",
		ToolCallID:  protocol.NewID(protocol.PrefixToolCall),
		MessageID:   protocol.NewID(protocol.PrefixMessage),
		Questions:   prompt(),
	}
}

func TestReplyResolvesExactlyOnce(t *testing.T) {
	t.Parallel()

	broker, rec := newBroker(t, question.Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pending, results := ask(t, broker, ctx, request("ses_1"))
	if pending.ID == "" || pending.Questions[0].Question != "Which database?" {
		t.Fatalf("pending = %+v", pending)
	}
	if asked := rec.last(protocol.EventQuestionAsked).(*protocol.QuestionAskedData); asked.Question.ID != pending.ID {
		t.Errorf("asked event = %+v, want %q", asked, pending.ID)
	}

	reply, err := broker.Reply(ctx, "ses_1", pending.ID,
		[][]string{{"Postgres"}, {"Now", "Later"}}, false, "", "")
	if err != nil {
		t.Fatalf("Reply: %v", err)
	}
	if reply.Answers[0][0] != "Postgres" || len(reply.Answers[1]) != 2 {
		t.Errorf("reply = %+v", reply)
	}
	got := <-results
	if got.err != nil {
		t.Fatalf("Ask: %v", got.err)
	}
	if got.reply.QuestionID != pending.ID || got.reply.Answers[1][1] != "Later" {
		t.Errorf("Ask reply = %+v", got.reply)
	}

	// A late reply gets the winner instead of overwriting it.
	_, err = broker.Reply(ctx, "ses_1", pending.ID, [][]string{{"SQLite"}}, false, "", "")
	var already *question.AlreadyRepliedError
	if !errors.As(err, &already) {
		t.Fatalf("late reply = %v, want AlreadyRepliedError", err)
	}
	if already.Reply.Answers[0][0] != "Postgres" {
		t.Errorf("winner = %+v", already.Reply)
	}
	if pending := broker.Pending("ses_1"); len(pending) != 0 {
		t.Errorf("pending after reply = %+v", pending)
	}
	if rec.count(protocol.EventQuestionReplied) != 1 {
		t.Errorf("replied events = %d, want 1", rec.count(protocol.EventQuestionReplied))
	}
}

func TestDismissedSkipsTheQuestion(t *testing.T) {
	t.Parallel()

	broker, rec := newBroker(t, question.Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pending, results := ask(t, broker, ctx, request("ses_1"))

	if _, err := broker.Reply(ctx, "ses_1", pending.ID, [][]string{{"ignored"}}, true, "not now", ""); err != nil {
		t.Fatalf("Reply: %v", err)
	}
	got := <-results
	var dismissed *question.DismissedError
	if !errors.As(got.err, &dismissed) {
		t.Fatalf("Ask = %v, want DismissedError", got.err)
	}
	if dismissed.Message != "not now" {
		t.Errorf("dismiss message = %q", dismissed.Message)
	}
	if got.reply != nil {
		t.Errorf("dismissed Ask returned a reply: %+v", got.reply)
	}
	replied := rec.last(protocol.EventQuestionReplied).(*protocol.QuestionRepliedData)
	if !replied.Dismissed || len(replied.Answers[0]) != 0 {
		t.Errorf("replied event = %+v, want dismissed with no answers", replied)
	}
}

func TestContextCancellationFailsTheQuestion(t *testing.T) {
	t.Parallel()

	broker, rec := newBroker(t, question.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	pending, results := ask(t, broker, ctx, request("ses_1"))
	cancel()

	got := <-results
	var cancelled *question.CancelledError
	if !errors.As(got.err, &cancelled) || cancelled.Reason != question.CancelInterrupted {
		t.Fatalf("Ask = %v, want interrupted", got.err)
	}
	if !errors.Is(got.err, question.ErrCancelled) {
		t.Error("errors.Is(err, ErrCancelled) = false")
	}
	event := rec.last(protocol.EventQuestionCancelled).(*protocol.QuestionCancelledData)
	if event.QuestionID != pending.ID || event.Reason != question.CancelInterrupted {
		t.Errorf("cancelled event = %+v", event)
	}
	// A cancelled question accepts no reply.
	if _, err := broker.Reply(context.Background(), "ses_1", pending.ID, nil, false, "", ""); !errors.Is(err, question.ErrNotPending) {
		t.Errorf("reply after cancel = %v, want ErrNotPending", err)
	}
}

func TestCancelSessionFailsEveryPendingQuestion(t *testing.T) {
	t.Parallel()

	broker, rec := newBroker(t, question.Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	first, firstResult := ask(t, broker, ctx, request("ses_1"))
	second, secondResult := ask(t, broker, ctx, request("ses_1"))
	other, otherResult := ask(t, broker, ctx, request("ses_2"))

	if n := broker.CancelSession("ses_1", question.CancelShutdown); n != 2 {
		t.Fatalf("CancelSession = %d, want 2", n)
	}
	for _, result := range []<-chan askResult{firstResult, secondResult} {
		got := <-result
		var cancelled *question.CancelledError
		if !errors.As(got.err, &cancelled) || cancelled.Reason != question.CancelShutdown {
			t.Errorf("Ask = %v, want shutdown", got.err)
		}
	}
	if pending := broker.Pending("ses_1"); len(pending) != 0 {
		t.Errorf("pending after shutdown = %+v", pending)
	}
	// Another session's question is untouched.
	if pending := broker.Pending("ses_2"); len(pending) != 1 || pending[0].ID != other.ID {
		t.Errorf("other session pending = %+v", pending)
	}
	if rec.count(protocol.EventQuestionCancelled) != 2 {
		t.Errorf("cancelled events = %d, want 2", rec.count(protocol.EventQuestionCancelled))
	}
	cancelled := rec.last(protocol.EventQuestionCancelled).(*protocol.QuestionCancelledData)
	if cancelled.QuestionID != first.ID && cancelled.QuestionID != second.ID {
		t.Errorf("last cancelled event = %+v, want one of the session's questions", cancelled)
	}
	if cancelled.Reason != question.CancelShutdown {
		t.Errorf("last cancelled reason = %q, want shutdown", cancelled.Reason)
	}

	cancel()
	<-otherResult
}

func TestTimeoutFailsTheQuestion(t *testing.T) {
	t.Parallel()

	broker, rec := newBroker(t, question.Options{Timeout: 100 * time.Millisecond})
	_, results := ask(t, broker, context.Background(), request("ses_1"))
	got := <-results
	var cancelled *question.CancelledError
	if !errors.As(got.err, &cancelled) || cancelled.Reason != question.CancelTimeout {
		t.Fatalf("Ask = %v, want timeout", got.err)
	}
	event := rec.last(protocol.EventQuestionCancelled).(*protocol.QuestionCancelledData)
	if event.Reason != question.CancelTimeout {
		t.Errorf("cancelled event = %+v", event)
	}
}

func TestSeveralAnswersBelowTheTotalCapAreAccepted(t *testing.T) {
	t.Parallel()

	broker, _ := newBroker(t, question.Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pending, results := ask(t, broker, ctx, request("ses_1"))

	// The 8 KiB bound is per answer, not per prompt. Two 5 KiB selections on
	// the multi-select prompt are legal and together stay under the 32 KiB
	// payload cap.
	fiveKiB := strings.Repeat("x", 5<<10)
	reply, err := broker.Reply(ctx, "ses_1", pending.ID,
		[][]string{{"Postgres"}, {fiveKiB, fiveKiB}}, false, "", "")
	if err != nil {
		t.Fatalf("Reply: %v", err)
	}
	if len(reply.Answers[1]) != 2 {
		t.Errorf("answers = %+v", reply.Answers)
	}
	<-results
}

func TestInvalidAnswersLeaveTheQuestionPending(t *testing.T) {
	t.Parallel()

	broker, _ := newBroker(t, question.Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pending, results := ask(t, broker, ctx, request("ses_1"))

	cases := []struct {
		name      string
		answers   [][]string
		message   string
		dismissed bool
	}{
		{name: "more answers than questions", answers: [][]string{{"a"}, {"b"}, {"c"}}},
		{name: "two values for a single select", answers: [][]string{{"Postgres", "SQLite"}}},
		{name: "too many values", answers: [][]string{nil, make([]string, question.MaxAnswers+1)}},
		{name: "answer too large", answers: [][]string{{strings.Repeat("x", question.MaxAnswerBytes+1)}}},
		{name: "message too long", answers: [][]string{{"a"}}, message: strings.Repeat("m", question.MaxMessageRunes+1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := broker.Reply(ctx, "ses_1", pending.ID, tc.answers, tc.dismissed, tc.message, "")
			var invalid *question.InvalidAnswersError
			if !errors.As(err, &invalid) {
				t.Fatalf("Reply = %v, want InvalidAnswersError", err)
			}
			if got := broker.Pending("ses_1"); len(got) != 1 {
				t.Errorf("invalid reply resolved the question: %+v", got)
			}
		})
	}

	if _, err := broker.Reply(ctx, "ses_1", pending.ID, [][]string{{"Postgres"}}, false, "", ""); err != nil {
		t.Fatalf("valid reply: %v", err)
	}
	<-results
}

func TestReplyIsScopedToItsSession(t *testing.T) {
	t.Parallel()

	broker, _ := newBroker(t, question.Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pending, results := ask(t, broker, ctx, request("ses_1"))

	if _, err := broker.Reply(ctx, "ses_2", pending.ID, [][]string{{"Postgres"}}, false, "", ""); !errors.Is(err, question.ErrNotPending) {
		t.Fatalf("cross-session reply = %v, want ErrNotPending", err)
	}
	if _, err := broker.Reply(ctx, "ses_1", pending.ID, [][]string{{"Postgres"}}, false, "", ""); err != nil {
		t.Fatalf("own reply: %v", err)
	}
	<-results
}

func TestPendingIsOrderedAndCopied(t *testing.T) {
	t.Parallel()

	broker, _ := newBroker(t, question.Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	results := make([]<-chan askResult, 3)
	for i := range results {
		ch := make(chan askResult, 1)
		results[i] = ch
		req := request("ses_1")
		go func() {
			reply, err := broker.Ask(ctx, req)
			ch <- askResult{reply: reply, err: err}
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(broker.Pending("ses_1")) == len(results) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	pending := broker.Pending("ses_1")
	if len(pending) != 3 {
		t.Fatalf("pending = %+v", pending)
	}
	for i := 1; i < len(pending); i++ {
		if pending[i].CreatedAt < pending[i-1].CreatedAt {
			t.Errorf("pending is not in creation order: %+v", pending)
		}
	}
	// Mutating the returned snapshot cannot change broker state.
	pending[0].Questions[0].Question = "changed"
	if got := broker.Pending("ses_1")[0].Questions[0].Question; got == "changed" {
		t.Error("Pending returned an alias into broker state")
	}
	ids := make([]string, len(pending))
	for i, p := range pending {
		ids[i] = p.ID
	}
	for _, id := range ids {
		if _, err := broker.Reply(ctx, "ses_1", id, nil, true, "", ""); err != nil {
			t.Fatalf("dismiss: %v", err)
		}
	}
	for _, result := range results {
		<-result
	}
}
