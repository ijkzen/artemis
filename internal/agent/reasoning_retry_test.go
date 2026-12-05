package agent_test

import (
	"context"
	"io"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// reasoningRetryModel emits reasoning on the first attempt and then fails with
// a retryable error before any text or signature. The second attempt emits its
// own reasoning and a signature. A merged message would have the second
// signature attached to the first attempt's text.
type reasoningRetryModel struct {
	calls int
}

func (m *reasoningRetryModel) Stream(context.Context, provider.Request) (provider.Stream, error) {
	m.calls++
	return &reasoningRetryStream{attempt: m.calls}, nil
}

type reasoningRetryStream struct {
	attempt int
	step    int
	closed  bool
}

func (s *reasoningRetryStream) Next(ctx context.Context) (provider.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.closed {
		return nil, io.EOF
	}
	if s.attempt == 1 {
		if s.step == 0 {
			s.step++
			return &provider.ReasoningDelta{
				Text: "first-thought",
				Meta: &provider.ProviderMeta{
					ProviderID: "p", ModelID: "m", Protocol: provider.ProtocolAnthropicMessages,
				},
			}, nil
		}
		return nil, &provider.Error{Code: provider.CodeRateLimited, Message: "retry", Retryable: true}
	}
	switch s.step {
	case 0:
		s.step++
		return &provider.ReasoningDelta{
			Text: "second-thought",
			Meta: &provider.ProviderMeta{
				ProviderID: "p", ModelID: "m", Protocol: provider.ProtocolAnthropicMessages,
				Signature: "sig-second",
			},
		}, nil
	case 1:
		s.step++
		return &provider.TextDelta{Text: "answer"}, nil
	default:
		s.closed = true
		return &provider.Finish{Reason: "stop"}, nil
	}
}

func (s *reasoningRetryStream) Close() error {
	s.closed = true
	return nil
}

func TestReasoningBeforeRetryStartsANewMessage(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	model := &reasoningRetryModel{}
	runtime := startRuntime(t, store, model, nil)
	if _, _, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "hello", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	if execution := waitTerminalExecution(t, store, session.ID); execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want success", execution)
	}

	messages, err := store.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var assistant []state.Message
	for _, message := range messages {
		if message.Role == protocol.MessageRoleAssistant {
			assistant = append(assistant, message)
		}
	}
	if len(assistant) != 2 {
		t.Fatalf("assistant messages = %d (%+v), want the reasoning-only attempt and its continuation", len(assistant), assistant)
	}
	if assistant[0].Text != "" || len(assistant[0].Reasoning) != 1 ||
		assistant[0].Reasoning[0].Text != "first-thought" {
		t.Errorf("first message = %+v, want only the first attempt's reasoning", assistant[0])
	}
	if len(assistant[1].Reasoning) != 1 ||
		assistant[1].Reasoning[0].Text != "second-thought" ||
		assistant[1].Reasoning[0].Meta == nil ||
		assistant[1].Reasoning[0].Meta.Signature != "sig-second" {
		t.Errorf("second message reasoning = %+v, want its own signed artifact", assistant[1].Reasoning)
	}
}

// reasoningOverflowModel emits reasoning and then a terminal context overflow.
// It counts calls so a compaction triggered after reasoning is visible.
type reasoningOverflowModel struct {
	mu    sync.Mutex
	calls int
}

func (m *reasoningOverflowModel) Stream(context.Context, provider.Request) (provider.Stream, error) {
	m.mu.Lock()
	m.calls++
	m.mu.Unlock()
	return &reasoningOverflowStream{}, nil
}

func (m *reasoningOverflowModel) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

type reasoningOverflowStream struct {
	step int
}

func (s *reasoningOverflowStream) Next(ctx context.Context) (provider.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.step == 0 {
		s.step++
		return &provider.ReasoningDelta{
			Text: "first-thought",
			Meta: &provider.ProviderMeta{
				ProviderID: "p", ModelID: "m", Protocol: provider.ProtocolAnthropicMessages,
			},
		}, nil
	}
	return nil, &provider.Error{Code: provider.CodeContextOverflow, Message: "too long"}
}

func (s *reasoningOverflowStream) Close() error { return nil }

func TestReasoningBeforeOverflowDoesNotCompact(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	seedCompactionTurn(t, store, session.ID, "earlier question", "earlier answer")
	model := &reasoningOverflowModel{}
	runtime := startRuntime(t, store, model, nil)
	if _, _, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "hello", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusFailed || execution.Code != provider.CodeContextOverflow {
		t.Fatalf("execution = %+v, want a context_overflow failure", execution)
	}
	if calls := model.count(); calls != 1 {
		t.Errorf("provider calls = %d, want no compaction after reasoning output", calls)
	}
	messages, err := store.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	last := messages[len(messages)-1]
	if last.Role != protocol.MessageRoleAssistant || last.Text != "" ||
		len(last.Reasoning) != 1 || last.Reasoning[0].Text != "first-thought" {
		t.Errorf("last message = %+v, want the reasoning-only attempt", last)
	}
}
