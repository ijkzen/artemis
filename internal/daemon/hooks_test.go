package daemon_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

// TestPromptHookSeesAttachmentsAsFiles proves prompt attachments reach the
// hook as PromptInput.FileAttachment entries with their stored name, and that
// removing a file removes the attachment from the admitted message.
func TestPromptHookSeesAttachmentsAsFiles(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	registry := hook.NewRegistry()
	var seen hook.SessionPrompt
	registry.OnSessionPrompt(func(event *hook.SessionPrompt) {
		seen = *event
		seen.Prompt.Files = append([]hook.PromptInputFileAttachment(nil), event.Prompt.Files...)
	})
	env := newPromptHookEnv(t, registry)
	attachment, err := env.store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: env.session.ID,
		Filename:  "notes.txt",
		Reader:    strings.NewReader("hook attachment bytes"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	prompt, err := env.handler.CreatePrompt(ctx, &protocol.PromptRequest{
		Text:        protocol.NewOptString("see file"),
		Attachments: []protocol.AttachmentRef{{AttachmentID: protocol.ID(attachment.ID)}},
	}, protocol.CreatePromptParams{ID: protocol.ID(env.session.ID)})
	if err != nil {
		t.Fatalf("CreatePrompt: %v", err)
	}
	if len(seen.Prompt.Files) != 1 {
		t.Fatalf("hook files = %+v, want the one attachment", seen.Prompt.Files)
	}
	file := seen.Prompt.Files[0]
	if file.URI != "attachment://"+attachment.ID || file.Name != "notes.txt" {
		t.Errorf("hook file = %+v, want attachment://%s named notes.txt", file, attachment.ID)
	}
	stored, err := env.store.GetMessage(ctx, string(prompt.Message.ID))
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	if len(stored.Attachments) != 1 || stored.Attachments[0].Filename != "notes.txt" {
		t.Errorf("stored attachments = %+v, want notes.txt kept", stored.Attachments)
	}

	removeRegistry := hook.NewRegistry()
	removeRegistry.OnSessionPrompt(func(event *hook.SessionPrompt) {
		event.Prompt.Files = nil
	})
	removeEnv := newPromptHookEnv(t, removeRegistry)
	removeAttachment, err := removeEnv.store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: removeEnv.session.ID,
		Filename:  "drop.txt",
		Reader:    strings.NewReader("drop me"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	removed, err := removeEnv.handler.CreatePrompt(ctx, &protocol.PromptRequest{
		Text:        protocol.NewOptString("drop the file"),
		Attachments: []protocol.AttachmentRef{{AttachmentID: protocol.ID(removeAttachment.ID)}},
	}, protocol.CreatePromptParams{ID: protocol.ID(removeEnv.session.ID)})
	if err != nil {
		t.Fatalf("CreatePrompt with removing hook: %v", err)
	}
	removedStored, err := removeEnv.store.GetMessage(ctx, string(removed.Message.ID))
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	if len(removedStored.Attachments) != 0 {
		t.Errorf("stored attachments = %+v, want none after the hook removed the file", removedStored.Attachments)
	}
}

// TestPromptHookIsRetrySafeAfterFailedAdmission protects the retry cache when
// admission fails after the hook already ran.
func TestPromptHookIsRetrySafeAfterFailedAdmission(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	registry := hook.NewRegistry()
	calls := 0
	registry.OnSessionPrompt(func(event *hook.SessionPrompt) {
		calls++
		event.Prompt.Text += "!"
	})
	env := newPromptHookEnv(t, registry)
	other, err := env.store.CreateSession(ctx, env.workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	foreign, err := env.store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: other.ID,
		Filename:  "foreign.txt",
		Reader:    strings.NewReader("belongs elsewhere"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	clientID := protocol.NewID(protocol.PrefixMessage)
	request := &protocol.PromptRequest{
		ID:          protocol.NewOptID(protocol.ID(clientID)),
		Text:        protocol.NewOptString("retry me"),
		Attachments: []protocol.AttachmentRef{{AttachmentID: protocol.ID(foreign.ID)}},
	}
	if _, err := env.handler.CreatePrompt(ctx, request, protocol.CreatePromptParams{ID: protocol.ID(env.session.ID)}); err == nil {
		t.Fatal("first admission succeeded with a foreign attachment")
	}
	if calls != 1 {
		t.Fatalf("hook calls = %d, want 1 after the first attempt", calls)
	}
	if _, err := env.handler.CreatePrompt(ctx, request, protocol.CreatePromptParams{ID: protocol.ID(env.session.ID)}); err == nil {
		t.Fatal("second admission succeeded with a foreign attachment")
	}
	if calls != 1 {
		t.Errorf("hook calls = %d, want 1 after retrying a failed admission", calls)
	}
}

// TestPromptHookRunsOnceForConcurrentSameID proves concurrent submissions of
// one client message ID share a single hook run.
func TestPromptHookRunsOnceForConcurrentSameID(t *testing.T) {
	t.Parallel()

	registry := hook.NewRegistry()
	var calls atomic.Int64
	registry.OnSessionPrompt(func(event *hook.SessionPrompt) {
		calls.Add(1)
		time.Sleep(10 * time.Millisecond)
		event.Prompt.Text += "!"
	})
	env := newPromptHookEnv(t, registry)
	ctx := context.Background()
	clientID := protocol.NewID(protocol.PrefixMessage)
	results := make([]*protocol.Prompt, 2)
	errs := make([]error, 2)
	var wait sync.WaitGroup
	for i, text := range []string{"first", "second"} {
		wait.Add(1)
		go func() {
			defer wait.Done()
			results[i], errs[i] = env.handler.CreatePrompt(ctx, &protocol.PromptRequest{
				ID:   protocol.NewOptID(protocol.ID(clientID)),
				Text: protocol.NewOptString(text),
			}, protocol.CreatePromptParams{ID: protocol.ID(env.session.ID)})
		}()
	}
	wait.Wait()
	if calls.Load() != 1 {
		t.Errorf("hook calls = %d, want 1 for concurrent same-ID submissions", calls.Load())
	}
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("submission %d: %v", i, errs[i])
		}
	}
	if results[0].Message.ID != results[1].Message.ID || results[0].Message.Text != results[1].Message.Text {
		t.Errorf("results = %s/%q and %s/%q, want the same admitted message",
			results[0].Message.ID, results[0].Message.Text, results[1].Message.ID, results[1].Message.Text)
	}
}
