package clientcore

import (
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// HeldQueueDisposition is ZCode's heldQueueDisposition payload type, re-exported
// so shells never need to import protocol directly.
type HeldQueueDisposition = protocol.HeldQueueDisposition

// HeldQueueDisposition values mirror ZCode's heldQueueDisposition payload for
// the held-queue `choice` routing.
const (
	HeldQueueClearAndSend = protocol.HeldQueueDispositionClearQueueAndSend
	HeldQueueKeepAndSend  = protocol.HeldQueueDispositionKeepQueueAndSend
)

// HeldQueueSendChoice reports whether sending a prompt of delivery kind on this
// projection requires ZCode's held-queue confirmation (inputRouting mode
// `choice`: idle session, paused queue, pending queue items > 0, not stale and
// not compacting), and returns the pending queue item IDs in send order for
// the confirmation's staleness pin. Steer deliveries and non-ordinary queue
// deliveries do not enter `choice`.
func HeldQueueSendChoice(proj *SessionProjection, delivery protocol.InboxDelivery) ([]ID, bool) {
	if proj == nil || proj.Stale || deliveryOrQueue(delivery).Or(protocol.InboxDeliveryQueue) != protocol.InboxDeliveryQueue {
		return nil, false
	}
	if !proj.Session.InboxPaused.Or(false) ||
		proj.Session.InboxPauseReason.Or(protocol.SessionInboxPauseReasonStopped) != protocol.SessionInboxPauseReasonStopped ||
		proj.Compacting != nil {
		return nil, false
	}
	if proj.Execution != nil && proj.Execution.Status == protocol.ExecutionStatusRunning {
		return nil, false
	}
	if proj.Session.Status == protocol.SessionStatusBusy {
		return nil, false
	}
	ids := make([]ID, 0, len(proj.Inbox))
	for _, item := range proj.Inbox {
		if item.State == protocol.InboxStatePending && item.Delivery == protocol.InboxDeliveryQueue {
			ids = append(ids, item.ID)
		}
	}
	if len(ids) == 0 {
		return nil, false
	}
	return ids, true
}

// HeldQueueSendFailed reports whether a failed held-queue disposition send was
// refused because the queue changed since the confirmation dialog opened.
func HeldQueueSendStale(err error) bool {
	var api *clientkit.APIError
	return errors.As(err, &api) && api.Status == http.StatusConflict && api.Code == "held_queue_changed"
}
