package agent_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// The queue's scheduling gates: a paused session or an edit-locked item waits
// instead of starting, a user stop pauses the queue that has work queued, and
// a promoted item runs ahead of the queue after its superseding interrupt.

// waitNoExecution waits a short while and asserts the session never started.
func waitNoExecution(t *testing.T, store *state.Store, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if _, err := store.LatestExecution(context.Background(), sessionID); err == nil {
			t.Fatal("the session started an execution it must not have")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestPausedQueueWaitsForTheResume(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	model := fake.New(fake.Step{Deltas: []string{"answer"}})
	runtime := startRuntime(t, store, model, nil)

	// The pause protects queued work: the prompt is admitted first, so the
	// pause has something to hold.
	admitQueuedPrompt(t, store, session, "queued while paused")
	if err := store.PauseInbox(context.Background(), session.ID, protocol.InboxPauseStopped); err != nil {
		t.Fatalf("PauseInbox: %v", err)
	}
	if !store.InboxPaused(context.Background(), session.ID) {
		t.Fatal("the queue did not pause")
	}
	runtime.Wake(context.Background(), session.ID, session.WorkspaceID)
	waitNoExecution(t, store, session.ID)

	// The resume wakes the scheduler, and the queued prompt runs.
	if err := store.ResumeInbox(context.Background(), session.ID); err != nil {
		t.Fatalf("ResumeInbox: %v", err)
	}
	runtime.Wake(context.Background(), session.ID, session.WorkspaceID)
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}
}

func TestAnEditLockHoldsItsItemBack(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	model := fake.New(fake.Step{Deltas: []string{"answer"}})
	locks := &lockSource{held: map[string]bool{}}
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.Locks = locks
	})

	// Take the lock before waking the runtime: a lock taken after Wake races
	// with the first eligibility probe and cannot test lock gating.
	item, _, err := store.AdmitPrompt(context.Background(), session.ID,
		state.Prompt{Text: "locked while editing", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	locked := item.ID
	locks.hold(locked)
	runtime.Wake(context.Background(), session.ID, session.WorkspaceID)
	waitNoExecution(t, store, session.ID)

	// Releasing the lock lets the queue run.
	locks.release(locked)
	runtime.Wake(context.Background(), session.ID, session.WorkspaceID)
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}
}

// lockSource is the runtime's InboxLocks over a test map. The map carries a
// mutex: the test writes it while the scheduler's goroutines read it.
type lockSource struct {
	mu   sync.Mutex
	held map[string]bool
}

func (l *lockSource) hold(itemID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held[itemID] = true
}

func (l *lockSource) release(itemID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.held, itemID)
}

func (l *lockSource) Held(sessionID, itemID string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held[itemID] {
		return "ed_test"
	}
	return ""
}

func TestAUserStopPausesTheQueueWithWorkQueued(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	release := make(chan struct{})
	model := fake.New(
		fake.Step{Deltas: []string{"working"}, Hold: func(ctx context.Context) {
			select {
			case <-ctx.Done():
			case <-release:
			}
		}},
		fake.Step{Deltas: []string{"resumed"}},
	)
	runtime := startRuntime(t, store, model, nil)
	promptSession(t, store, runtime, session, "first")

	// The queued prompt waits while the first turn runs, so the stop has work
	// to protect.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := store.LatestExecution(context.Background(), session.ID); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first turn never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	promptSession(t, store, runtime, session, "queued")

	if !runtime.Interrupt(session.ID) {
		t.Fatal("the interrupt found no open execution")
	}
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusInterrupted {
		t.Fatalf("execution = %+v, want interrupted", execution)
	}
	close(release)

	// The stop held the remaining queue: only the queued prompt waits pending;
	// the interrupted item was consumed and never returns to the queue.
	sessionNow, err := store.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if !sessionNow.InboxPaused || sessionNow.InboxPauseReason != protocol.InboxPauseStopped {
		t.Fatalf("session = %+v, want a stop-paused queue", sessionNow)
	}
	items, err := store.ListPendingItems(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListPendingItems: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("pending items = %d, want only the one queued prompt", len(items))
	}
	firstMsg, err := store.GetMessage(context.Background(), items[0].MessageID)
	if err != nil {
		t.Fatalf("GetMessage remaining prompt: %v", err)
	}
	if firstMsg.Text != "queued" {
		t.Fatalf("remaining pending item text = %q, want queued prompt", firstMsg.Text)
	}

	if err := store.ResumeInbox(context.Background(), session.ID); err != nil {
		t.Fatalf("ResumeInbox: %v", err)
	}
	runtime.Wake(context.Background(), session.ID, session.WorkspaceID)
	// Wait for the queued item's own consumption rather than the previous
	// interrupted execution's terminal record.
	deadline = time.Now().Add(15 * time.Second)
	for {
		if countDurableEvents(t, store, session.ID, protocol.EventInboxConsumed) >= 2 {
			pending, listErr := store.ListPendingItems(context.Background(), session.ID)
			if listErr == nil && len(pending) == 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for queued prompt to be consumed after resume")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The original prompt is never delivered a second time: two deliveries
	// total (original once, queued once) and two real user messages.
	if got := countDurableEvents(t, store, session.ID, protocol.EventInboxDelivered); got != 2 {
		t.Fatalf("inbox.delivered count = %d, want 2", got)
	}
	messages, err := store.ListMessages(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	notices, err := store.MessageNotices(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	user := 0
	for _, message := range messages {
		if message.Role == protocol.MessageRoleUser && notices[message.ID] != protocol.MessageNoticeInterrupt {
			user++
		}
	}
	if user != 2 {
		t.Errorf("real user messages = %d, want 2 (interrupted prompt kept once + queued prompt)", user)
	}
}

func TestPromoteRunsTheQueuedItemAheadOfTheQueue(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	release := make(chan struct{})
	enteredHold := make(chan struct{})
	var holdOnce sync.Once
	model := fake.New(
		fake.Step{Deltas: []string{"working"}, Hold: func(ctx context.Context) {
			// Signal once the first turn is genuinely inside the held model
			// stream: by then its inbox item is delivered and published, so
			// superseding cannot race ahead of the first delivery.
			holdOnce.Do(func() { close(enteredHold) })
			// The stream stalls until the release or the supersede lands.
			select {
			case <-ctx.Done():
			case <-release:
			}
		}},
		fake.Step{Deltas: []string{"first answer"}},
		fake.Step{Deltas: []string{"promoted answer"}},
		fake.Step{Deltas: []string{"again"}},
		fake.Step{Deltas: []string{"last"}},
	)
	runtime := startRuntime(t, store, model, nil)
	// The delivery order tells the story: the promoted item must be the
	// first delivery after the supersede, ahead of the queue.
	subscription := store.SubscribeAll()
	recvCtx, cancelRecv := context.WithCancel(context.Background())
	var readerWG sync.WaitGroup
	t.Cleanup(func() {
		cancelRecv()
		subscription.Close()
		readerWG.Wait()
	})
	var mu sync.Mutex
	var delivered []string
	readerWG.Add(1)
	go func() {
		defer readerWG.Done()
		for {
			event, ok := subscription.Recv(recvCtx)
			if !ok {
				return
			}
			if event.Type != protocol.EventInboxDelivered {
				continue
			}
			var data protocol.InboxDeliveredData
			if json.Unmarshal(event.Data, &data) != nil {
				continue
			}
			mu.Lock()
			delivered = append(delivered, string(data.ItemID))
			mu.Unlock()
		}
	}()
	promptSession(t, store, runtime, session, "first")
	select {
	case <-enteredHold:
	case <-time.After(15 * time.Second):
		t.Fatal("the first turn never entered the held model stream")
	}
	second := admitQueuedPrompt(t, store, session, "second")
	third := admitQueuedPrompt(t, store, session, "third")
	_ = second

	// Run now: the running turn yields as superseded (its prompt stays in the
	// transcript, consumed, never re-run) and the promoted item delivers next,
	// ahead of the remaining queue.
	if err := store.PromoteItem(context.Background(), session.ID, third.ID); err != nil {
		t.Fatalf("PromoteItem: %v", err)
	}
	runtime.PromoteInbox(session.ID)
	runtime.Wake(context.Background(), session.ID, session.WorkspaceID)
	close(release)

	// Three deliveries total: first once, then promoted third, then second.
	// Four take four scheduler round-trips on the old requeue contract; here
	// supersede never re-runs first.
	deadline := time.Now().Add(30 * time.Second)
	for {
		mu.Lock()
		seen := len(delivered)
		mu.Unlock()
		if seen >= 3 {
			break
		}
		if time.Now().After(deadline) {
			items, listErr := store.ListPendingItems(context.Background(), session.ID)
			inbox, inboxErr := store.ListInbox(context.Background(), session.ID)
			latest, latestErr := store.LatestExecution(context.Background(), session.ID)
			t.Fatalf("deliveries = %d (%v), want three turns' worth; pending=%v (err %v) inbox=%v (err %v) latest=%+v (err %v)",
				seen, delivered, items, listErr, inbox, inboxErr, latest, latestErr)
		}
		time.Sleep(5 * time.Millisecond)
	}
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want the final turn to succeed", execution)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(delivered) != 3 {
		t.Fatalf("deliveries = %v, want exactly three (first, third, second — first never re-run)", delivered)
	}
	if delivered[1] != third.ID {
		t.Errorf("delivery order = %v, want the promoted item %s right after the supersede", delivered, third.ID[:12])
	}
	if indexOf(delivered, third.ID) > indexOf(delivered, second.ID) {
		t.Errorf("delivery order = %v, want the promoted item before the queued one", delivered)
	}
}

// indexOf returns the first position of the ID in the delivery order.
func indexOf(values []string, id string) int {
	for i, value := range values {
		if value == id {
			return i
		}
	}
	return len(values)
}

// admitQueuedPrompt admits a prompt without waking, so a running turn keeps
// running.
func admitQueuedPrompt(t *testing.T, store *state.Store, session *state.Session, text string) *state.InboxItem {
	t.Helper()
	_, item, err := store.AdmitPrompt(context.Background(), session.ID,
		state.Prompt{Text: text, Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	return item
}

var _ provider.Provider = (*fake.Provider)(nil)
