package state_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// The queue-management operations behind the composer's queue panel: every
// one is a durable event whose projection carries the change, so a withdraw
// removes the message with its item, an edit replaces it in place, and a
// promotion or a reorder decides what the session delivers next.

// deliverItem marks one item delivering, the way the execution's delivery
// event does.
func deliverItem(t *testing.T, store *state.Store, sessionID, itemID string) {
	t.Helper()
	if _, err := store.AppendBatch(context.Background(), sessionID, eventInput(t, protocol.EventInboxDelivered,
		&protocol.InboxDeliveredData{ItemID: itemID, ExecutionID: "exe_1"})); err != nil {
		t.Fatalf("mark delivering: %v", err)
	}
}

func TestWithdrawItemDropsTheMessageWithTheItem(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	first, _ := admitPrompt(t, store, session.ID, "", "keep", protocol.InboxDeliveryQueue)
	second, _ := admitPrompt(t, store, session.ID, "", "drop me", protocol.InboxDeliveryQueue)

	if err := store.WithdrawItem(context.Background(), session.ID, second.ID); err != nil {
		t.Fatalf("WithdrawItem: %v", err)
	}

	// The withdrawn prompt leaves the conversation with its item.
	items, err := store.ListInbox(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListInbox: %v", err)
	}
	if len(items) != 1 || items[0].ID != first.ID {
		t.Errorf("inbox = %+v, want only the first item", items)
	}
	messages, err := store.ListMessages(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	for _, message := range messages {
		if message.ID == second.ID {
			t.Errorf("the withdrawn message %s is still in the projection", message.ID)
		}
	}

	// A second withdraw is refused: the item is gone.
	if err := store.WithdrawItem(context.Background(), session.ID, second.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("second withdraw = %v, want ErrNotFound", err)
	}
}

func TestEditItemReplacesTheContentInPlace(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	item, _ := admitPrompt(t, store, session.ID, "", "first draft", protocol.InboxDeliveryQueue)

	edited, err := store.EditItem(context.Background(), session.ID, item.ID, "second draft", nil)
	if err != nil {
		t.Fatalf("EditItem: %v", err)
	}
	if edited.Text != "second draft" {
		t.Errorf("text = %q, want the replacement", edited.Text)
	}
	stateNow, err := store.SessionState(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("SessionState: %v", err)
	}
	for _, message := range stateNow.Messages {
		if message.ID == item.ID && message.Text != "second draft" {
			t.Errorf("projected text = %q, want the replacement", message.Text)
		}
	}
}

func TestPromoteItemPutsTheItemFirst(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	admitPrompt(t, store, session.ID, "", "first", protocol.InboxDeliveryQueue)
	admitPrompt(t, store, session.ID, "", "second", protocol.InboxDeliveryQueue)
	third, _ := admitPrompt(t, store, session.ID, "", "third", protocol.InboxDeliveryQueue)

	if err := store.PromoteItem(context.Background(), session.ID, third.ID); err != nil {
		t.Fatalf("PromoteItem: %v", err)
	}
	next, err := store.NextPendingItem(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("NextPendingItem: %v", err)
	}
	if next.ID != third.ID {
		t.Errorf("head = %s, want the promoted item %s", next.ID, third.ID)
	}
}

func TestReorderInboxAppliesTheListedOrder(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	first, _ := admitPrompt(t, store, session.ID, "", "one", protocol.InboxDeliveryQueue)
	second, _ := admitPrompt(t, store, session.ID, "", "two", protocol.InboxDeliveryQueue)

	if err := store.ReorderInbox(context.Background(), session.ID,
		[]string{second.ID, first.ID}); err != nil {
		t.Fatalf("ReorderInbox: %v", err)
	}
	items, err := store.ListPendingItems(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListPendingItems: %v", err)
	}
	if len(items) != 2 || items[0].ID != second.ID || items[1].ID != first.ID {
		t.Errorf("order = %s,%s, want the listed one", items[0].ID, items[1].ID)
	}
	// An item outside this session is refused.
	if err := store.ReorderInbox(context.Background(), session.ID, []string{"msg_absent"}); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("unknown item = %v, want ErrNotFound", err)
	}
}

func TestPauseAndResumeHoldTheQueue(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	admitPrompt(t, store, session.ID, "", "queued", protocol.InboxDeliveryQueue)

	if err := store.PauseInbox(context.Background(), session.ID, protocol.InboxPauseStopped); err != nil {
		t.Fatalf("PauseInbox: %v", err)
	}
	if !store.InboxPaused(context.Background(), session.ID) {
		t.Error("the queue is not paused after the pause event")
	}
	sessionNow, err := store.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if !sessionNow.InboxPaused || sessionNow.InboxPauseReason != protocol.InboxPauseStopped {
		t.Errorf("session = %+v, want a stop-paused queue", sessionNow)
	}

	if err := store.ResumeInbox(context.Background(), session.ID); err != nil {
		t.Fatalf("ResumeInbox: %v", err)
	}
	if store.InboxPaused(context.Background(), session.ID) {
		t.Error("the queue is still paused after the resume")
	}
	// Resuming an unpaused queue appends nothing and succeeds.
	if err := store.ResumeInbox(context.Background(), session.ID); err != nil {
		t.Errorf("second resume: %v", err)
	}
}

func TestPauseInboxLeavesAnEmptyQueueAlone(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	// The pause exists to protect queued work: with nothing queued it would
	// wedge the next prompt until a resume nobody knows they owe.
	if err := store.PauseInbox(context.Background(), session.ID, protocol.InboxPauseError); err != nil {
		t.Fatalf("PauseInbox: %v", err)
	}
	if store.InboxPaused(context.Background(), session.ID) {
		t.Error("an empty queue was paused")
	}
}

func TestQueueOpsRefuseADeliveringItem(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	item, _ := admitPrompt(t, store, session.ID, "", "busy", protocol.InboxDeliveryQueue)
	deliverItem(t, store, session.ID, item.ID)

	// A delivering item cannot be withdrawn, edited, or promoted: its turn
	// has begun.
	if err := store.WithdrawItem(context.Background(), session.ID, item.ID); !errors.Is(err, state.ErrInboxState) {
		t.Errorf("withdraw = %v, want ErrInboxState", err)
	}
	if _, err := store.EditItem(context.Background(), session.ID, item.ID, "no", nil); !errors.Is(err, state.ErrInboxState) {
		t.Errorf("edit = %v, want ErrInboxState", err)
	}
	if err := store.PromoteItem(context.Background(), session.ID, item.ID); !errors.Is(err, state.ErrInboxState) {
		t.Errorf("promote = %v, want ErrInboxState", err)
	}
}

func TestQueueOperationsReplayClean(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	first, _ := admitPrompt(t, store, session.ID, "", "one", protocol.InboxDeliveryQueue)
	second, _ := admitPrompt(t, store, session.ID, "", "two", protocol.InboxDeliveryQueue)

	if err := store.PromoteItem(context.Background(), session.ID, second.ID); err != nil {
		t.Fatalf("PromoteItem: %v", err)
	}
	if err := store.ReorderInbox(context.Background(), session.ID, []string{second.ID, first.ID}); err != nil {
		t.Fatalf("ReorderInbox: %v", err)
	}
	if err := store.PauseInbox(context.Background(), session.ID, protocol.InboxPauseManual); err != nil {
		t.Fatalf("PauseInbox: %v", err)
	}
	if err := store.ResumeInbox(context.Background(), session.ID); err != nil {
		t.Fatalf("ResumeInbox: %v", err)
	}
	if _, err := store.EditItem(context.Background(), session.ID, second.ID, "edited", nil); err != nil {
		t.Fatalf("EditItem: %v", err)
	}

	// The projections are pure functions of the log: a shadow replay of the
	// queue operations must agree with the live rows.
	report, err := store.CheckProjections(context.Background(), state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("CheckProjections: %v", err)
	}
	if !report.Clean {
		t.Errorf("projection drift: %+v", report.Drift)
	}
}
