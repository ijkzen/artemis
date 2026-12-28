package agent_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Invariant: a stalled provider stream (inactivity timeout) is retried like
// any transient transport failure when no tool has started; a retry that
// succeeds finishes the turn normally instead of pausing the inbox (P1-5).
func TestInactivityStreamTimeoutRetriesAndRecovers(t *testing.T) {
	t.Parallel()

	stall := fake.Step{Hold: func(ctx context.Context) { <-ctx.Done() }}
	models := fake.New(stall, fake.Step{Deltas: []string{"recovered after stall"}})
	store, session := newCompactionSession(t)
	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.InactivityTimeout = 40 * time.Millisecond
	})

	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	execution := promptAndWait(t, store, runtime, session, "do work")
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded after inactivity retry", execution)
	}
	if models.Calls() != 2 {
		t.Errorf("provider calls = %d, want 2 (stalled attempt + retry)", models.Calls())
	}
	if store.InboxPaused(context.Background(), session.ID) {
		t.Error("inbox was paused despite successful inactivity recovery")
	}
	messages, err := store.ListMessages(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range messages {
		if m.Role == protocol.MessageRoleAssistant && m.Status == protocol.MessageStatusComplete && strings.Contains(m.Text, "recovered after stall") {
			found = true
		}
	}
	if !found {
		t.Errorf("completed assistant messages lack recovered answer: %+v", messages)
	}

	// Live SSE subscribers must observe the transient session.retry status
	// event for the retry, and it must decode as SessionRetryData.
	sawRetryEvent := false
	for i := 0; i < 64; i++ {
		rctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		ev, ok := sub.Recv(rctx)
		cancel()
		if !ok {
			break
		}
		if ev.Type != protocol.EventSessionRetry {
			continue
		}
		decoded, err := protocol.DecodeEventData(ev.Type, ev.Version, ev.Data)
		if err != nil {
			t.Fatalf("decode session.retry data: %v", err)
		}
		payload, ok := decoded.(*protocol.SessionRetryData)
		if !ok || payload.Attempt != 1 || payload.MaxAttempts != agent.DefaultMaxRetries {
			t.Fatalf("session.retry payload = %+v, want attempt 1 of DefaultMaxRetries", decoded)
		}
		sawRetryEvent = true
		break
	}
	if !sawRetryEvent {
		t.Error("live subscriber did not receive session.retry transient event")
	}
}

// Invariant: a retry after partial assistant output persists the continuation
// prompt as a durable synthetic user message, so both the immediate next
// request and any later rebuild/restart see [assistant partial] -> [user
// continuation] with valid role alternation (P1-5, OpenCode Synthetic event).
func TestPartialStreamFailurePersistsContinuationPromptDurable(t *testing.T) {
	t.Parallel()

	models := fake.New(
		fake.Step{
			Deltas:    []string{"partial-answer"},
			FailAfter: 1,
			Err:       &provider.Error{Code: provider.CodeIncompleteStream, Message: "connection reset by peer", Retryable: true},
		},
		fake.Step{Deltas: []string{"complete-answer"}},
	)
	store, session := newCompactionSession(t)
	runtime := startRuntime(t, store, models, nil)

	execution := promptAndWait(t, store, runtime, session, "stream please")
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded after partial-stream retry", execution)
	}
	if models.Calls() != 2 {
		t.Fatalf("provider calls = %d, want 2", models.Calls())
	}

	// Second model call must carry the partial assistant output followed by
	// the continuation user prompt at the tail.
	reqs := models.Requests()
	if len(reqs) < 2 {
		t.Fatalf("requests = %d", len(reqs))
	}
	msgs := reqs[1].Messages
	if len(msgs) < 3 {
		t.Fatalf("second request messages = %+v, want user prompt + partial assistant + continuation user", msgs)
	}
	last := msgs[len(msgs)-1]
	prev := msgs[len(msgs)-2]
	if prev.Role != provider.RoleAssistant || prev.Text != "partial-answer" {
		t.Errorf("message before continuation = %+v, want assistant partial-answer", prev)
	}
	if last.Role != provider.RoleUser || !strings.Contains(last.Text, "interrupted") || !strings.Contains(last.Text, "Continue") {
		t.Errorf("continuation message = %+v, want user continuation prompt", last)
	}

	// Durable store holds the same alternation and marks continuation synthetic.
	stored, err := store.ListMessages(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	var continuation *state.Message
	notices, err := store.MessageNotices(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range stored {
		m := stored[i]
		roles = append(roles, string(m.Role))
		if m.Role == protocol.MessageRoleUser && strings.Contains(m.Text, "interrupted") && strings.Contains(m.Text, "Continue") {
			continuation = &stored[i]
		}
	}
	joinedRoles := strings.Join(roles, ",")
	if !strings.Contains(joinedRoles, "assistant,user,assistant") {
		var detail []string
		for _, m := range stored {
			txt := m.Text
			if len(txt) > 40 {
				txt = txt[:40]
			}
			detail = append(detail, string(m.Role)+"("+m.ID+":"+txt+")")
		}
		t.Errorf("stored message roles = %s, want assistant -> continuation user -> assistant sequence; detail=%v", joinedRoles, detail)
	}
	if continuation == nil {
		t.Fatal("no durable continuation user message found in store")
	}
	if notices[continuation.ID] != string(protocol.MessageNoticeSynthetic) {
		t.Errorf("continuation notice = %q, want synthetic", notices[continuation.ID])
	}
}
