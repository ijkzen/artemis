package state_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// ReadConversation must return one consistent snapshot where every message in
// Messages has its creation seq in Seqs (no cross-query torn read dropping
// messages), and its checkpoint-bounded branch must exclude pre-boundary rows.
func TestReadConversationConsistentSnapshotAndBoundaryBranch(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	ws, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	sess, err := store.CreateSession(ctx, ws.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	seedTurns := func(n int) (userIDs, assistantIDs []string) {
		t.Helper()
		for i := 0; i < n; i++ {
			m, item, err := store.AdmitPrompt(ctx, sess.ID,
				state.Prompt{Text: fmt.Sprintf("q-%d", i), Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
			if err != nil {
				t.Fatalf("AdmitPrompt: %v", err)
			}
			aID := protocol.NewID(protocol.PrefixMessage)
			if _, err := store.AppendBatch(ctx, sess.ID,
				state.EventInput{Type: protocol.EventMessageStarted, Version: 1, Data: mustJSON(t, &protocol.MessageStartedData{MessageID: aID, Step: 1})},
				state.EventInput{Type: protocol.EventMessageCompleted, Version: 1, Data: mustJSON(t, &protocol.MessageCompletedData{MessageID: aID, Text: "ok"})},
				state.EventInput{Type: protocol.EventInboxConsumed, Version: 1, Data: mustJSON(t, &protocol.InboxConsumedData{ItemID: item.ID})},
			); err != nil {
				t.Fatalf("AppendBatch assistant: %v", err)
			}
			userIDs = append(userIDs, m.ID)
			assistantIDs = append(assistantIDs, aID)
		}
		return userIDs, assistantIDs
	}

	_, a1 := seedTurns(5)
	seqs, err := store.MessageCreationSeqs(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	boundarySeq := seqs[a1[4]] // boundary after assistant #5
	uAfter, _ := seedTurns(5)  // 10 more messages after boundary (turns 6..10)
	firstKept := uAfter[0]     // first user message after boundary

	compID := protocol.NewID(protocol.PrefixCompaction)
	if _, err := store.BeginCompaction(ctx, sess.ID, state.CompactionBeginInput{
		ID: compID, Trigger: protocol.CompactionTriggerManual, Agent: "compaction",
		Summary: "sum", Recent: "recent", Model: "m", BeforeTokens: 100,
		FirstKeptMessageID: firstKept, SummarizedThroughMessageID: a1[4], ThroughSeq: boundarySeq,
	}); err != nil {
		t.Fatalf("BeginCompaction: %v", err)
	}
	if _, err := store.CompleteCompaction(ctx, sess.ID, state.CompactionCompleteInput{
		ID: compID, Agent: "compaction", Trigger: protocol.CompactionTriggerManual,
		Summary: "sum", Recent: "recent", Model: "m", Mode: state.CompactionModeCheckpoint,
		FirstKeptMessageID: firstKept, SummarizedThroughMessageID: a1[4], BeforeTokens: 100, AfterTokens: 20,
	}); err != nil {
		t.Fatalf("CompleteCompaction: %v", err)
	}

	bounded, err := store.ReadConversation(ctx, sess.ID)
	if err != nil {
		t.Fatalf("ReadConversation bounded: %v", err)
	}
	if bounded.BoundarySeq != boundarySeq {
		t.Fatalf("BoundarySeq = %d, want %d (ThroughSeq)", bounded.BoundarySeq, boundarySeq)
	}
	// 10 turns seeded = 20 messages; boundary after turn 5's assistant leaves
	// turns 6..10 = 10 tail messages; pre-boundary 10 excluded.
	if len(bounded.Messages) != 10 {
		t.Fatalf("tail messages = %d, want 10 (pre-boundary 10 excluded)", len(bounded.Messages))
	}
	for _, m := range bounded.Messages {
		if bounded.Seqs[m.ID] <= boundarySeq {
			t.Errorf("message %s has seq %d, want > boundary %d", m.ID, bounded.Seqs[m.ID], boundarySeq)
		}
	}

	// Concurrent external writers while ReadConversation runs: every returned
	// message must still carry its creation seq in the same snapshot's Seqs.
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		n := 0
		for {
			select {
			case <-stop:
				return
			default:
			}
			n++
			_, _, err := store.AdmitPrompt(ctx, sess.ID,
				state.Prompt{Text: fmt.Sprintf("concurrent-%d", n), Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
			if err != nil {
				return
			}
		}
	}()

	closeStop := func() { close(stop) }
	t.Cleanup(func() {
		select {
		case <-done:
			return
		default:
			closeStop()
			<-done
		}
	})

	for i := 0; i < 40; i++ {
		snap, err := store.ReadConversation(ctx, sess.ID)
		if err != nil {
			t.Fatalf("ReadConversation under concurrent writes: %v", err)
		}
		for _, m := range snap.Messages {
			if snap.Seqs[m.ID] == 0 {
				t.Fatalf("torn snapshot: message %s missing creation seq", m.ID)
			}
		}
	}
}
