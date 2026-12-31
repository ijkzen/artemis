package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// fullConversationRefSnapshot loads ALL conversation rows through public store
// getters exactly like pre-P1-1 loadConversation did, serving as the parity
// oracle for the boundary-pushed snapshot and snapshot-reuse step-1 changes.
func fullConversationRefSnapshot(t *testing.T, ctx context.Context, store *state.Store, sessionID string) *conversationSnapshot {
	t.Helper()
	messages, err := store.ListMessages(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	exchanges, err := store.ToolExchanges(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	latest, err := store.LatestCompaction(ctx, sessionID)
	if errors.Is(err, state.ErrNotFound) {
		latest = nil
	} else if err != nil {
		t.Fatal(err)
	}
	seqs, err := store.MessageCreationSeqs(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	notices, err := store.MessageNotices(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return &conversationSnapshot{messages: messages, exchanges: exchanges, latest: latest, seqs: seqs, notices: notices}
}

func seedRichToolTurn(t *testing.T, ctx context.Context, store *state.Store, sessionID string, idx int, attachID string, synthetic bool) string {
	t.Helper()
	userID := ""
	var events []state.EventInput
	if attachID != "" && !synthetic {
		m, item, err := store.AdmitPrompt(ctx, sessionID,
			state.Prompt{Text: strings.Repeat("attached question ", 5) + string(rune('a'+idx%26)), AttachmentIDs: []string{attachID}, Delivery: protocol.InboxDeliveryQueue},
			state.DefaultInboxLimit)
		if err != nil {
			t.Fatalf("AdmitPrompt with attachment: %v", err)
		}
		userID = m.ID
		events = append(events, eventInput(protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: item.ID}))
	}
	if userID == "" {
		userID = protocol.NewID(protocol.PrefixMessage)
		created := &protocol.MessageCreatedData{
			MessageID: userID, Role: protocol.MessageRoleUser,
			Text: strings.Repeat("rich question ", 6) + string(rune('a'+idx%26)),
		}
		if synthetic {
			created.Notice = protocol.MessageNoticeSynthetic
			created.Description = "Synthetic context"
		}
		events = append(events, eventInput(protocol.EventMessageCreated, created))
	}
	aID := protocol.NewID(protocol.PrefixMessage)
	tc1, tc2 := protocol.NewID(protocol.PrefixToolCall), protocol.NewID(protocol.PrefixToolCall)
	events = append(events,
		eventInput(protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: aID, Step: 1}),
		eventInput(protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: tc1, Tool: "read", MessageID: aID, Input: json.RawMessage(`{"path":"a.go"}`),
		}),
		eventInput(protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: tc2, Tool: "bash", MessageID: aID, Input: json.RawMessage(`{"command":"ls"}`),
		}),
		eventInput(protocol.EventToolSuccess, &protocol.ToolSuccessData{
			ToolCallID: tc1, Tool: "read", DurationMs: 12,
			Content: []protocol.ToolContentPart{{Type: "text", Text: "file contents alpha"}},
		}),
		eventInput(protocol.EventToolFailed, &protocol.ToolFailedData{
			ToolCallID: tc2, Tool: "bash", DurationMs: 20,
			Error: protocol.ToolErrorData{Type: "tool_error", Message: "command failed loudly"},
		}),
		eventInput(protocol.EventMessageCompleted, &protocol.MessageCompletedData{
			MessageID: aID, Text: "rich answer with tools " + string(rune('a'+idx%26)),
			Reasoning: []protocol.MessageReasoningData{{Text: "chain of thought segment"}},
		}),
	)
	if _, err := store.AppendBatch(ctx, sessionID, events...); err != nil {
		t.Fatalf("seedRichToolTurn AppendBatch: %v", err)
	}
	return userID
}

// After P1-1 step 2, checkpoint-bounded loadConversation and full legacy loads
// must build byte-identical provider requests to the historical full-load
// snapshot, while bounded loads actually drop pre-boundary rows from SQL.
func TestBoundaryLoadConversationMatchesFullLoadParity(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, ws, sess := openIntBenchStore(t, t.TempDir(), nil)
	t.Cleanup(func() { _ = store.Close() })

	rt := New(store, Options{
		Provider:      intBenchDefaultProvider(),
		Model:         "bench/model",
		ContextWindow: 1_000_000,
	})

	att, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: sess.ID, Filename: "notes.txt", Reader: strings.NewReader("attachment text body"), MaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}

	// Phase A: 10 rich turns before checkpoint 1 (turn 3 has synthetic notice, turn 4 has attachment).
	for i := 0; i < 10; i++ {
		a := ""
		if i == 4 {
			a = att.ID
		}
		seedRichToolTurn(t, ctx, store, sess.ID, i, a, i == 3)
	}
	target := rt.compactionTargetFor(ctx, sess.ID, ws.ID, nil)
	_, skipped, err := rt.runCompaction(ctx, sess.ID, target, protocol.CompactionTriggerManual, "")
	if err != nil || skipped {
		t.Fatalf("checkpoint 1 compaction: skipped=%v err=%v", skipped, err)
	}

	// Phase B: 4 turns between checkpoint 1 and checkpoint 2 -> older pre-boundary
	// tail for checkpoint 1 that checkpoint 2 must also exclude from boundary.
	for i := 10; i < 14; i++ {
		seedRichToolTurn(t, ctx, store, sess.ID, i, "", false)
	}
	_, skipped, err = rt.runCompaction(ctx, sess.ID, target, protocol.CompactionTriggerManual, "")
	if err != nil || skipped {
		t.Fatalf("checkpoint 2 compaction: skipped=%v err=%v", skipped, err)
	}

	// Phase C: 3 active tail turns after checkpoint 2 (one with attachment,
	// one synthetic notice) + 1 external admitted prompt still pending in inbox.
	for i := 14; i < 17; i++ {
		a := ""
		if i == 15 {
			a = att.ID
		}
		seedRichToolTurn(t, ctx, store, sess.ID, i, a, i == 16)
	}
	if _, _, err := store.AdmitPrompt(ctx, sess.ID,
		state.Prompt{Text: "pending external steer prompt", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt pending: %v", err)
	}

	t.Run("checkpoint boundary load matches full reference bytes", func(t *testing.T) {
		snap, err := rt.loadConversation(ctx, sess.ID)
		if err != nil {
			t.Fatalf("loadConversation: %v", err)
		}
		read, err := store.ReadConversation(ctx, sess.ID)
		if err != nil {
			t.Fatalf("ReadConversation: %v", err)
		}
		if read.BoundarySeq <= 0 {
			t.Fatalf("expected bounded checkpoint read (BoundarySeq>0), got %d", read.BoundarySeq)
		}
		full := fullConversationRefSnapshot(t, ctx, store, sess.ID)
		gotReq := rt.requestForSnapshot(ctx, snap)
		fullReq := rt.requestForSnapshot(ctx, full)
		b1, err := json.Marshal(gotReq)
		if err != nil {
			t.Fatal(err)
		}
		b2, err := json.Marshal(fullReq)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b1, b2) {
			t.Fatalf("bounded request JSON differs from full-load reference:\n got len=%d\nwant len=%d", len(b1), len(b2))
		}
		if !equalContextItemIDs(rt.activeHistory(snap), rt.activeHistory(full)) {
			t.Fatal("activeHistory item sequence differs between bounded and full snapshots")
		}
		// Bounded snapshot actually loaded fewer messages than full table.
		if len(snap.messages) >= len(full.messages) {
			t.Fatalf("bounded snapshot loaded %d messages, not smaller than full %d", len(snap.messages), len(full.messages))
		}
		// Expected tail message count = activeHistory message items (excludes
		// checkpoint item itself; pending admitted prompt IS in messages table).
		wantTail := 0
		for _, it := range rt.activeHistory(full) {
			if it.message != nil {
				wantTail++
			}
		}
		if len(snap.messages) != wantTail {
			t.Fatalf("bounded loaded messages = %d, want exact active tail count %d", len(snap.messages), wantTail)
		}
	})

	t.Run("legacy structured row uses full compatibility branch and preserves recent-context", func(t *testing.T) {
		// Find two early user messages uEarly < uKeep by creation seq so
		// AppendCompaction's messagePrecedes check holds, then append a legacy
		// structured row with empty Recent -> becomes newest completed compaction.
		fullBefore := fullConversationRefSnapshot(t, ctx, store, sess.ID)
		var uEarly, uKeep string
		users := []string{}
		for _, m := range fullBefore.messages {
			if m.Role == protocol.MessageRoleUser && fullBefore.notices[m.ID] != string(protocol.MessageNoticeSynthetic) {
				users = append(users, m.ID)
			}
		}
		if len(users) < 6 {
			t.Fatalf("expected >=6 plain user messages, got %d", len(users))
		}
		uEarly, uKeep = users[0], users[3]
		legacy, err := store.AppendCompaction(ctx, sess.ID, state.CompactionInput{
			Agent: "compaction", Trigger: protocol.CompactionTriggerManual,
			Summary: "legacy structured summary", Recent: "", Model: "bench/model",
			FirstKeptMessageID: uKeep, SummarizedThroughMessageID: uEarly, BeforeTokens: 500, AfterTokens: 100,
		})
		if err != nil {
			t.Fatalf("AppendCompaction legacy: %v", err)
		}
		_ = legacy

		snap, err := rt.loadConversation(ctx, sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		read, err := store.ReadConversation(ctx, sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		if read.BoundarySeq != 0 {
			t.Fatalf("legacy non-checkpoint row must take full branch (BoundarySeq=0), got %d", read.BoundarySeq)
		}
		if len(snap.messages) != len(fullBefore.messages) {
			t.Fatalf("legacy branch loaded %d messages, want full %d", len(snap.messages), len(fullBefore.messages))
		}
		fullRef := fullConversationRefSnapshot(t, ctx, store, sess.ID)
		gotJSON, _ := json.Marshal(rt.requestForSnapshot(ctx, snap))
		fullJSON, _ := json.Marshal(rt.requestForSnapshot(ctx, fullRef))
		if !bytes.Equal(gotJSON, fullJSON) {
			t.Fatal("legacy structured branch request differs from full-load reference")
		}
		gotReq := rt.requestForSnapshot(ctx, snap)
		hasRecentBlock := false
		for _, m := range gotReq {
			if strings.Contains(m.Text, "<recent-context>\n") && strings.Contains(m.Text, "[User]:") {
				hasRecentBlock = true
				break
			}
		}
		if !hasRecentBlock {
			t.Fatalf("legacy Recent==\"\" branch failed to serialize recent-context from historical kept messages")
		}
	})
}

func equalContextItemIDs(a, b []compactionContextItem) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		aid, bid := "", ""
		if a[i].message != nil {
			aid = a[i].message.ID
		}
		if b[i].message != nil {
			bid = b[i].message.ID
		}
		if aid != bid || (a[i].compaction == nil) != (b[i].compaction == nil) {
			return false
		}
	}
	return true
}
