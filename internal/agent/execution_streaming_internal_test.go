package agent

import (
	"context"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Invariant: committing a message completion immediately removes only that
// message's live stream, so a later panic cannot recover and complete it again.
func TestCompleteMessageClearsOnlyItsStreamingEntry(t *testing.T) {
	t.Parallel()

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
	otherSession, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession other: %v", err)
	}

	runtime := New(store, Options{})
	messageID := protocol.NewID(protocol.PrefixMessage)
	if _, err := store.AppendBatch(ctx, session.ID,
		eventInput(protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID}),
	); err != nil {
		t.Fatalf("start message: %v", err)
	}
	runtime.setStreaming(session.ID, messageID, "partial")
	runtime.setStreaming(otherSession.ID, "other-message", "unrelated")

	if err := runtime.completeMessage(ctx, session.ID, messageID, "partial", nil, nil); err != nil {
		t.Fatalf("completeMessage: %v", err)
	}
	if _, _, ok := runtime.Streaming(session.ID); ok {
		t.Fatal("completed message still has a streaming entry")
	}
	if _, text, ok := runtime.Streaming(otherSession.ID); !ok || text != "unrelated" {
		t.Fatalf("unrelated streaming entry = %q, %v; want preserved", text, ok)
	}
	message, err := store.GetMessage(ctx, messageID)
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	if message.Status != protocol.MessageStatusComplete || message.Text != "partial" {
		t.Errorf("completed message = %+v, want complete partial text", message)
	}
}
