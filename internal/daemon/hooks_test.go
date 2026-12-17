package daemon_test

import (
	"context"
	"testing"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

type promptHookEnv struct {
	store     *state.Store
	handler   *daemon.Handler
	workspace *state.Workspace
	session   *state.Session
}

func newPromptHookEnv(t *testing.T, registry *hook.Registry) *promptHookEnv {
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
	handler := daemon.NewHandler(store, protocol.Meta{}, nil, nil, nil, false, daemon.WithHooks(registry))
	return &promptHookEnv{store: store, handler: handler, workspace: workspace, session: session}
}

// TestPromptHookRewritesTextAndDeliveryBeforeAdmission proves the session
// prompt hook runs before durable admission and its text and delivery edits
// become the canonical stored user input.
func TestPromptHookRewritesTextAndDeliveryBeforeAdmission(t *testing.T) {
	t.Parallel()

	registry := hook.NewRegistry()
	var seen hook.SessionPrompt
	registry.OnSessionPrompt(func(event *hook.SessionPrompt) {
		seen = *event
		event.Prompt.Text = "hooked prompt"
		event.Delivery = hook.DeliverySteer
	})
	env := newPromptHookEnv(t, registry)
	prompt, err := env.handler.CreatePrompt(context.Background(), &protocol.PromptRequest{
		Text: protocol.NewOptString("original prompt"),
	}, protocol.CreatePromptParams{ID: protocol.ID(env.session.ID)})
	if err != nil {
		t.Fatalf("CreatePrompt: %v", err)
	}
	if prompt.Message.Text != "hooked prompt" {
		t.Errorf("stored message text = %q, want the hook's text", prompt.Message.Text)
	}
	if prompt.Inbox.Delivery != protocol.InboxDeliverySteer {
		t.Errorf("inbox delivery = %q, want steer from the hook", prompt.Inbox.Delivery)
	}
	if seen.SessionID != env.session.ID {
		t.Errorf("hook session = %q, want %q", seen.SessionID, env.session.ID)
	}
	if seen.MessageID != string(prompt.Message.ID) {
		t.Errorf("hook messageID = %q, want the admitted message ID %q", seen.MessageID, prompt.Message.ID)
	}
	if seen.Prompt.Text != "original prompt" || seen.Delivery != hook.DeliveryQueue {
		t.Errorf("hook event = %+v, want the original text and queue delivery", seen)
	}
	stored, err := env.store.GetMessage(context.Background(), string(prompt.Message.ID))
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	if stored.Text != "hooked prompt" {
		t.Errorf("durable message text = %q, want the hooked text", stored.Text)
	}
}

// TestPromptHookDoesNotRerunForAnAdmittedID proves a retried admission with
// the same client ID returns the original prompt without rerunning hooks,
// matching OpenCode's retry-safe prompt hook contract.
func TestPromptHookDoesNotRerunForAnAdmittedID(t *testing.T) {
	t.Parallel()

	registry := hook.NewRegistry()
	calls := 0
	registry.OnSessionPrompt(func(event *hook.SessionPrompt) {
		calls++
		event.Prompt.Text = "first " + event.Prompt.Text
	})
	env := newPromptHookEnv(t, registry)
	ctx := context.Background()
	clientID := protocol.NewID(protocol.PrefixMessage)
	first, err := env.handler.CreatePrompt(ctx, &protocol.PromptRequest{
		ID:   protocol.NewOptID(protocol.ID(clientID)),
		Text: protocol.NewOptString("admission"),
	}, protocol.CreatePromptParams{ID: protocol.ID(env.session.ID)})
	if err != nil {
		t.Fatalf("first CreatePrompt: %v", err)
	}
	if calls != 1 || first.Message.Text != "first admission" {
		t.Fatalf("first admission = calls %d text %q, want one hook run and the hooked text", calls, first.Message.Text)
	}
	second, err := env.handler.CreatePrompt(ctx, &protocol.PromptRequest{
		ID:   protocol.NewOptID(protocol.ID(clientID)),
		Text: protocol.NewOptString("changed"),
	}, protocol.CreatePromptParams{ID: protocol.ID(env.session.ID)})
	if err != nil {
		t.Fatalf("second CreatePrompt: %v", err)
	}
	if calls != 1 {
		t.Errorf("hook calls = %d, want 1 after a duplicate admission", calls)
	}
	if second.Message.ID != first.Message.ID || second.Message.Text != "first admission" {
		t.Errorf("repeat admission = %s/%q, want the original %s/%q",
			second.Message.ID, second.Message.Text, first.Message.ID, first.Message.Text)
	}
}
