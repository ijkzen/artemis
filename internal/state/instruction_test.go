package state_test

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func appendInstructionSynthetic(t *testing.T, store *state.Store, sessionID string, paths ...string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"instruction": map[string]any{"paths": paths},
	})
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	id := protocol.NewID(protocol.PrefixMessage)
	if _, err := store.Append(context.Background(), sessionID, protocol.EventMessageCreated, protocol.EventVersion1, mustInstructionJSON(t, protocol.MessageCreatedData{
		MessageID:   id,
		Role:        protocol.MessageRoleUser,
		Text:        "Instructions from: " + paths[0],
		Notice:      protocol.MessageNoticeSynthetic,
		Description: "Loaded AGENTS.md",
		Metadata:    raw,
	})); err != nil {
		t.Fatalf("append instruction synthetic: %v", err)
	}
	return id
}

func mustInstructionJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return raw
}

// ActiveInstructionPaths counts only instruction metadata on synthetic
// messages inside the model-visible context after the newest compaction.
func TestActiveInstructionPathsTracksCompactionWindowAndRestart(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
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

	seedStateTurn(t, store, session.ID, "first user")
	synID := appendInstructionSynthetic(t, store, session.ID, "/ws/a/AGENTS.md", "/ws/b/AGENTS.md")
	// A non-instruction synthetic message (background guidance) must not add paths.
	if _, err := store.Append(ctx, session.ID, protocol.EventMessageCreated, protocol.EventVersion1, mustInstructionJSON(t, protocol.MessageCreatedData{
		MessageID: protocol.NewID(protocol.PrefixMessage), Role: protocol.MessageRoleUser,
		Text: "background note", Notice: protocol.MessageNoticeSynthetic,
	})); err != nil {
		t.Fatalf("append background synthetic: %v", err)
	}

	paths, err := store.ActiveInstructionPaths(ctx, session.ID)
	if err != nil {
		t.Fatalf("ActiveInstructionPaths: %v", err)
	}
	if len(paths) != 2 || !paths["/ws/a/AGENTS.md"] || !paths["/ws/b/AGENTS.md"] {
		t.Fatalf("active paths = %v, want the two recorded paths", paths)
	}

	// Compaction keeps the user turn after the synthetic message, so the
	// synthetic leaves active model history and its paths become loadable again.
	kept := seedStateTurn(t, store, session.ID, "second user")
	if _, err := store.AppendCompaction(ctx, session.ID, state.CompactionInput{
		Agent: "compaction", Trigger: protocol.CompactionTriggerManual, Summary: "earlier context",
		FirstKeptMessageID: kept, SummarizedThroughMessageID: synID,
	}); err != nil {
		t.Fatalf("AppendCompaction: %v", err)
	}
	paths, err = store.ActiveInstructionPaths(ctx, session.ID)
	if err != nil {
		t.Fatalf("ActiveInstructionPaths after compaction: %v", err)
	}
	if len(paths) != 0 {
		t.Errorf("paths after summarizing synthetic = %v, want empty", paths)
	}

	// Re-inject after compaction and verify the fresh ledger survives reopen.
	reID := appendInstructionSynthetic(t, store, session.ID, "/ws/a/AGENTS.md")
	if reID == synID {
		t.Fatal("unexpected duplicate message ID")
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	store, err = state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	paths, err = store.ActiveInstructionPaths(ctx, session.ID)
	if err != nil {
		t.Fatalf("ActiveInstructionPaths after reopen: %v", err)
	}
	if len(paths) != 1 || !paths["/ws/a/AGENTS.md"] {
		t.Errorf("reopened active paths = %v, want only re-injected path", paths)
	}

	// Import preserves message.created bytes verbatim, so metadata and active
	// context deduplication carry into an imported session too.
	archive := exportArchive(t, store, session.ID, false)
	importedStore, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open import store: %v", err)
	}
	t.Cleanup(func() { _ = importedStore.Close() })
	importWorkspace, err := importedStore.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("register import workspace: %v", err)
	}
	if _, err := importedStore.ImportSessions(ctx, importWorkspace.ID, bytes.NewReader(archive)); err != nil {
		t.Fatalf("ImportSessions: %v", err)
	}
	paths, err = importedStore.ActiveInstructionPaths(ctx, session.ID)
	if err != nil || len(paths) != 1 || !paths["/ws/a/AGENTS.md"] {
		t.Errorf("imported active paths = %v, err = %v; want re-injected path", paths, err)
	}
}

func seedStateTurn(t *testing.T, store *state.Store, sessionID, text string) string {
	t.Helper()
	ctx := context.Background()
	msg, item, err := store.AdmitPrompt(ctx, sessionID, state.Prompt{
		Text: text, Delivery: protocol.InboxDeliveryQueue,
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	assistant := protocol.NewID(protocol.PrefixMessage)
	if _, err := store.AppendBatch(ctx, sessionID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: assistant, Step: 1}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{MessageID: assistant, Text: "ok"}),
		eventInput(t, protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: item.ID}),
	); err != nil {
		t.Fatalf("AppendBatch turn: %v", err)
	}
	return msg.ID
}
