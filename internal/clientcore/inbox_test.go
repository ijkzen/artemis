package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// The queue events the composer's queue panel renders from: the pause flag
// and its reason ride the session, the edit lock rides the item, an edit
// replaces the message and the panel's preview in place, a remove drops the
// message with the item, and a promotion reorders the queue.

// queueSync seeds a focused session with one delivered exchange and two
// pending queue items: first, then second.
func queueSync() *protocol.SessionSync {
	sync := emptySync(protocol.ID(testSession))
	sync.Messages = []protocol.Message{
		{ID: "msg_done", Role: protocol.MessageRoleAssistant, Text: "done", Status: protocol.MessageStatusComplete},
		{ID: "msg_first", Role: protocol.MessageRoleUser, Text: "first", Status: protocol.MessageStatusComplete},
		{ID: "msg_second", Role: protocol.MessageRoleUser, Text: "second", Status: protocol.MessageStatusComplete},
	}
	sync.Inbox = []protocol.InboxItem{
		{ID: "msg_first", MessageID: "msg_first", Delivery: protocol.InboxDeliveryQueue, State: protocol.InboxStatePending},
		{ID: "msg_second", MessageID: "msg_second", Delivery: protocol.InboxDeliveryQueue, State: protocol.InboxStatePending},
	}
	return sync
}

// queueProjection waits for the projection to carry n pending queue items.
func queueProjection(t *testing.T, server *clientcore.ServerCore, n int) clientcore.SessionProjection {
	t.Helper()
	var projection clientcore.SessionProjection
	awaitCore(t, func() bool {
		projection, _ = server.Session(protocol.ID(testSession))
		return len(projection.Inbox) == n
	}, "the queue to settle")
	return projection
}

func TestQueueEventsReduceIntoTheProjection(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), queueSync())
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	projection := queueProjection(t, server, 2)
	// The previews the sync read joined carry the panel's text.
	if preview, ok := projection.InboxPreviews["msg_second"]; !ok || preview.Text != "second" {
		t.Errorf("preview = %+v/%v, want the second prompt's text", preview, ok)
	}

	// The pause rides the session with its reason.
	fake.publish(durableEvent(protocol.EventInboxPaused,
		protocol.InboxPausedData{Reason: protocol.InboxPauseStopped},
		protocol.ID(testSession), 3, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ = server.Session(protocol.ID(testSession))
		paused, _ := projection.Session.InboxPaused.Get()
		return paused
	}, "the pause to arrive")
	projection, _ = server.Session(protocol.ID(testSession))
	if reason, _ := projection.Session.InboxPauseReason.Get(); string(reason) != "stopped" {
		t.Errorf("pause reason = %q, want stopped", reason)
	}

	// The resume clears it.
	fake.publish(durableEvent(protocol.EventInboxResumed,
		protocol.InboxResumedData{}, protocol.ID(testSession), 4, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ = server.Session(protocol.ID(testSession))
		paused, _ := projection.Session.InboxPaused.Get()
		return !paused
	}, "the resume to arrive")

	// The edit lock rides the item, and its release clears it.
	fake.publish(controlEvent(protocol.EventInboxLocked,
		protocol.InboxLockedData{ItemID: "msg_second", Editor: "ed_a"},
		protocol.ID(testSession)))
	awaitCore(t, func() bool {
		projection, _ = server.Session(protocol.ID(testSession))
		item := findProjectionInbox(projection, "msg_second")
		if item == nil {
			return false
		}
		lock, _ := item.EditLock.Get()
		return lock.Editor == "ed_a"
	}, "the lock to arrive")
	fake.publish(controlEvent(protocol.EventInboxUnlocked,
		protocol.InboxUnlockedData{ItemID: "msg_second"}, protocol.ID(testSession)))
	awaitCore(t, func() bool {
		projection, _ = server.Session(protocol.ID(testSession))
		item := findProjectionInbox(projection, "msg_second")
		if item == nil {
			return false
		}
		_, locked := item.EditLock.Get()
		return !locked
	}, "the release to arrive")

	// An edit replaces the message and the preview in place.
	fake.publish(durableEvent(protocol.EventInboxEdited,
		protocol.InboxEditedData{ItemID: "msg_second", MessageID: "msg_second", Text: "edited"},
		protocol.ID(testSession), 5, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ = server.Session(protocol.ID(testSession))
		if preview, ok := projection.InboxPreviews["msg_second"]; ok && preview.Text == "edited" {
			return true
		}
		return false
	}, "the edit to arrive")

	// A promotion puts the item at the queue's head.
	fake.publish(durableEvent(protocol.EventInboxPromoted,
		protocol.InboxPromotedData{ItemID: "msg_second"},
		protocol.ID(testSession), 6, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ = server.Session(protocol.ID(testSession))
		return len(projection.Inbox) > 0 && string(projection.Inbox[0].ID) == "msg_second"
	}, "the promotion to arrive")

	// A remove drops the item with its message and the preview.
	fake.publish(durableEvent(protocol.EventInboxRemoved,
		protocol.InboxRemovedData{ItemID: "msg_second", MessageID: "msg_second"},
		protocol.ID(testSession), 7, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ = server.Session(protocol.ID(testSession))
		if findProjectionInbox(projection, "msg_second") != nil {
			return false
		}
		if _, ok := projection.InboxPreviews["msg_second"]; ok {
			return false
		}
		for _, message := range projection.Messages {
			if string(message.ID) == "msg_second" {
				return false
			}
		}
		return true
	}, "the removal to arrive")
}

func findProjectionInbox(projection clientcore.SessionProjection, id string) *protocol.InboxItem {
	for i := range projection.Inbox {
		if string(projection.Inbox[i].ID) == id {
			return &projection.Inbox[i]
		}
	}
	return nil
}

func TestQueuedInboxHidesOnlyPendingQueueItems(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	sync := queueSync()
	sync.Inbox = append(sync.Inbox, protocol.InboxItem{
		ID: "msg_steer", MessageID: "msg_steer",
		Delivery: protocol.InboxDeliverySteer, State: protocol.InboxStatePending,
	})
	fake.setSync(protocol.ID(testSession), sync)
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	projection := queueProjection(t, server, 3)
	if _, queued := projection.QueuedInbox("msg_first"); !queued {
		t.Error("a pending queue item is not reported queued")
	}
	// A pending steer shows in the conversation immediately, not the panel.
	if _, queued := projection.QueuedInbox("msg_steer"); queued {
		t.Error("a pending steer is reported queued")
	}
	if _, queued := projection.QueuedInbox("msg_done"); queued {
		t.Error("an assistant message is reported queued")
	}
}
