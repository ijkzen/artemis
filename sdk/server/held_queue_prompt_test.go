package server_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

func stopAWithQueuedBC(t *testing.T, client *sdk.Client, sessionID protocol.ID, enteredA <-chan struct{}) (b, c *protocol.Prompt) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pa, err := client.Prompt(ctx, sessionID, sdk.PromptRequest{Text: "prompt A"})
	if err != nil {
		t.Fatalf("prompt A: %v", err)
	}
	_ = pa
	select {
	case <-enteredA:
	case <-ctx.Done():
		t.Fatal("turn A never entered provider hold")
	}
	b, err = client.Prompt(ctx, sessionID, sdk.PromptRequest{Text: "queued B"})
	if err != nil {
		t.Fatalf("prompt B: %v", err)
	}
	c, err = client.Prompt(ctx, sessionID, sdk.PromptRequest{Text: "queued C"})
	if err != nil {
		t.Fatalf("prompt C: %v", err)
	}
	if err := client.Interrupt(ctx, sessionID); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	waitFor(t, "queue paused with B and C pending and turn A interrupted", func() bool {
		s, err := client.SessionSync(ctx, sessionID)
		if err != nil {
			return false
		}
		paused, _ := s.Session.InboxPaused.Get()
		exec, ok := s.Execution.Get()
		return paused && len(s.Inbox) == 2 && ok && exec.Status == protocol.ExecutionStatusInterrupted
	})
	return b, c
}

// Invariant (ZCode heldQueue keepQueueAndSend): on a held queue after
// user stop, explicit keepQueueAndSend never wedges behind the pause and never
// re-runs prompt A; the new prompt runs immediately while B and C stay held.
func TestHeldQueueKeepDispositionRunsNewPromptAndKeepsOldQueueHeld(t *testing.T) {
	t.Parallel()

	enteredA := make(chan struct{})
	var once sync.Once
	model := fake.New(
		fake.Step{Deltas: []string{"partial A"}, Hold: func(ctx context.Context) {
			once.Do(func() { close(enteredA) })
			<-ctx.Done()
		}},
		fake.Step{Deltas: []string{"D reply"}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model, SuppressMemoryExtraction: true})
	ws := createWorkspace(t, client)
	ses := createSession(t, client, ws.ID, "held queue keep")
	ctx := context.Background()

	b, c := stopAWithQueuedBC(t, client, ses.ID, enteredA)

	// Server-side sync hides the model-only marker and records A interrupted.
	syncBefore, err := client.SessionSync(ctx, ses.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	sawPromptA := false
	for _, m := range syncBefore.Messages {
		if m.Notice.Or("") == protocol.MessageNoticeInterrupt {
			t.Fatalf("interrupt marker leaked into SessionSync.Messages: %+v", m)
		}
		if m.Text == "prompt A" {
			sawPromptA = true
		}
	}
	if !sawPromptA {
		t.Fatal("stopped prompt A missing from SessionSync.Messages")
	}
	foundTiming := false
	for _, tm := range syncBefore.TurnTimings {
		if tm.Status == protocol.ExecutionStatusInterrupted {
			foundTiming = true
		}
	}
	if !foundTiming {
		t.Errorf("TurnTimings after stop lack an interrupted turn: %+v", syncBefore.TurnTimings)
	}

	if _, err := client.Prompt(ctx, ses.ID, sdk.PromptRequest{
		Text: "prompt D", HeldQueueDisposition: protocol.HeldQueueDispositionKeepQueueAndSend,
	}); err != nil {
		t.Fatalf("prompt D keepQueueAndSend failed: %v", err)
	}
	waitFor(t, "D reply completed with B,C still held and queue still paused", func() bool {
		s, err := client.SessionSync(ctx, ses.ID)
		if err != nil {
			return false
		}
		paused, _ := s.Session.InboxPaused.Get()
		return paused && len(s.Inbox) == 2 && hasCompleteText(s, "D reply")
	})

	if got := model.Calls(); got != 2 {
		t.Fatalf("model calls = %d, want 2 (A attempt + D only; B,C,A not run)", got)
	}
	// Queue delivery ledger: only A and D were delivered to turns; B and C
	// have zero inbox.delivered events while held.
	deliveries := map[string]int{}
	for env, logErr := range client.SessionLog(ctx, ses.ID, 0, false) {
		if logErr != nil {
			t.Fatalf("SessionLog: %v", logErr)
		}
		if env.Type == protocol.EventInboxDelivered {
			data, derr := protocol.DecodeEventData(env.Type, protocol.EventVersion1, env.Data)
			if derr != nil {
				t.Fatalf("decode inbox.delivered: %v", derr)
			}
			deliveries[string(data.(*protocol.InboxDeliveredData).ItemID)]++
		}
	}
	for _, id := range []string{string(b.Inbox.ID), string(c.Inbox.ID)} {
		if deliveries[id] != 0 {
			t.Errorf("held item %s delivered %d times, want 0", id, deliveries[id])
		}
	}
	sAfter, _ := client.SessionSync(ctx, ses.ID)
	ids := map[string]bool{}
	for _, item := range sAfter.Inbox {
		ids[string(item.ID)] = true
	}
	if !ids[string(b.Inbox.ID)] || !ids[string(c.Inbox.ID)] {
		t.Errorf("pending queue after D = %+v, want still B and C", sAfter.Inbox)
	}
}

// Invariant (ZCode clearQueueAndSend + expectedHeldQueueItemIds staleness):
// stale confirmation 409s without mutating anything; a fresh confirmation
// withdraws pending queue items with their never-delivered messages and runs
// the new prompt immediately.
func TestHeldQueueClearAndSendChecksExpectedIDsAndClearsQueue(t *testing.T) {
	t.Parallel()

	enteredA := make(chan struct{})
	var once sync.Once
	model := fake.New(
		fake.Step{Deltas: []string{"partial A"}, Hold: func(ctx context.Context) {
			once.Do(func() { close(enteredA) })
			<-ctx.Done()
		}},
		fake.Step{Deltas: []string{"E reply"}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model, SuppressMemoryExtraction: true})
	ws := createWorkspace(t, client)
	ses := createSession(t, client, ws.ID, "held queue clear")
	ctx := context.Background()

	b, c := stopAWithQueuedBC(t, client, ses.ID, enteredA)

	_, err := client.Prompt(ctx, ses.ID, sdk.PromptRequest{
		Text:                     "stale prompt E",
		HeldQueueDisposition:     protocol.HeldQueueDispositionClearQueueAndSend,
		ExpectedHeldQueueItemIDs: []protocol.ID{protocol.ID(protocol.NewID(protocol.PrefixMessage))},
	})
	wantAPIError(t, err, http.StatusConflict, "held_queue_changed")

	mid, _ := client.SessionSync(ctx, ses.ID)
	if len(mid.Inbox) != 2 || hasCompleteText(mid, "stale prompt E") {
		t.Fatalf("stale confirmation mutated queue or admitted prompt: %+v", mid.Inbox)
	}
	for _, m := range mid.Messages {
		if m.Text == "stale prompt E" {
			t.Fatal("stale confirmation created a durable user message")
		}
	}

	_, err = client.Prompt(ctx, ses.ID, sdk.PromptRequest{
		Text:                     "fresh prompt E",
		HeldQueueDisposition:     protocol.HeldQueueDispositionClearQueueAndSend,
		ExpectedHeldQueueItemIDs: []protocol.ID{c.Inbox.ID, b.Inbox.ID},
	})
	if err != nil {
		t.Fatalf("fresh clearQueueAndSend failed: %v", err)
	}
	waitFor(t, "E reply completed and old queue cleared and consumed", func() bool {
		s, err := client.SessionSync(ctx, ses.ID)
		if err != nil {
			return false
		}
		paused, _ := s.Session.InboxPaused.Get()
		return !paused && len(s.Inbox) == 0 && hasCompleteText(s, "E reply")
	})

	sAfter, _ := client.SessionSync(ctx, ses.ID)
	for _, m := range sAfter.Messages {
		if m.ID == b.Message.ID || m.ID == c.Message.ID || m.Text == "queued B" || m.Text == "queued C" {
			t.Errorf("cleared queue item's message still in transcript: %+v", m)
		}
	}
	if got := model.Calls(); got != 2 {
		t.Errorf("model calls = %d, want 2 (A attempt + E only; cleared B,C never ran)", got)
	}
}

func hasCompleteText(s *protocol.SessionSync, text string) bool {
	for _, m := range s.Messages {
		if m.Text == text && m.Status == protocol.MessageStatusComplete {
			return true
		}
	}
	return false
}

// Invariant: withdrawing the last held item leaves an invisible pause flag;
// the next prompt admission must release that empty pause and run now rather
// than sitting forever in a paused queue whose banner has no rows to show.
func TestHeldQueueEmptiedByWithdrawRunsNextPromptImmediately(t *testing.T) {
	t.Parallel()

	enteredA := make(chan struct{})
	var once sync.Once
	model := fake.New(
		fake.Step{Deltas: []string{"partial A"}, Hold: func(ctx context.Context) {
			once.Do(func() { close(enteredA) })
			<-ctx.Done()
		}},
		fake.Step{Deltas: []string{"after withdraw reply"}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model, SuppressMemoryExtraction: true})
	ws := createWorkspace(t, client)
	ses := createSession(t, client, ws.ID, "held queue emptied")
	ctx := context.Background()

	// Hold A, queue only B, stop A -> queue paused/stopped with B pending.
	pa, err := client.Prompt(ctx, ses.ID, sdk.PromptRequest{Text: "prompt A"})
	if err != nil || pa == nil {
		t.Fatalf("prompt A: %v", err)
	}
	select {
	case <-enteredA:
	case <-time.After(10 * time.Second):
		t.Fatal("turn A never entered hold")
	}
	b, err := client.Prompt(ctx, ses.ID, sdk.PromptRequest{Text: "queued B only"})
	if err != nil {
		t.Fatalf("prompt B: %v", err)
	}
	if err := client.Interrupt(ctx, ses.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "queue paused with only B pending", func() bool {
		s, err := client.SessionSync(ctx, ses.ID)
		if err != nil {
			return false
		}
		paused, _ := s.Session.InboxPaused.Get()
		return paused && len(s.Inbox) == 1 && s.Inbox[0].ID == b.Inbox.ID
	})
	if err := client.API().RemoveInboxItem(ctx, protocol.RemoveInboxItemParams{ID: ses.ID, ItemID: b.Inbox.ID}); err != nil {
		t.Fatalf("withdraw B: %v", err)
	}

	if _, err := client.Prompt(ctx, ses.ID, sdk.PromptRequest{Text: "after withdraw prompt"}); err != nil {
		t.Fatalf("prompt after withdraw: %v", err)
	}
	waitFor(t, "after-withdraw prompt answered without manual resume", func() bool {
		s, err := client.SessionSync(ctx, ses.ID)
		if err != nil {
			return false
		}
		paused, _ := s.Session.InboxPaused.Get()
		return !paused && len(s.Inbox) == 0 && hasCompleteText(s, "after withdraw reply")
	})
}
