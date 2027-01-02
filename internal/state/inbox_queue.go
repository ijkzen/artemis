package state

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// The queue-management operations behind the inbox endpoints. Every one is a
// durable event append whose projection carries the change, so a restart and
// every client see the same queue.

// WithdrawItem removes a pending item from the session's inbox by appending
// inbox.removed. The message it would have delivered leaves the conversation
// with it. A delivering or consumed item is ErrInboxState; a missing one is
// ErrNotFound.
func (s *Store) WithdrawItem(ctx context.Context, sessionID, itemID string) error {
	item, err := s.GetInboxItem(ctx, itemID)
	if err != nil {
		return err
	}
	if item.SessionID != sessionID {
		return fmt.Errorf("%w: inbox item", ErrNotFound)
	}
	if item.State != protocol.InboxStatePending {
		return fmt.Errorf("%w: %s is %s", ErrInboxState, itemID, item.State)
	}
	data, err := json.Marshal(protocol.InboxRemovedData{ItemID: itemID, MessageID: item.MessageID})
	if err != nil {
		return fmt.Errorf("state: encode inbox.removed: %w", err)
	}
	_, err = s.Append(ctx, sessionID, protocol.EventInboxRemoved, protocol.EventVersion1, data)
	return err
}

// EditItem replaces a pending item's text and attachments in place by
// appending inbox.edited, and returns the edited message. AttachmentIDs name
// attachments already uploaded for the session, in part order; the list is a
// replacement, so an empty list removes the message's attachments. A
// delivering or consumed item is ErrInboxState.
func (s *Store) EditItem(ctx context.Context, sessionID, itemID, text string, attachmentIDs []string) (*Message, error) {
	var message Message
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		item, err := readInboxItem(ctx, w.tx, itemID)
		if err != nil {
			return err
		}
		if item.SessionID != sessionID {
			return fmt.Errorf("%w: inbox item", ErrNotFound)
		}
		if item.State != protocol.InboxStatePending {
			return fmt.Errorf("%w: %s is %s", ErrInboxState, itemID, item.State)
		}
		attachments, err := readAttachments(ctx, w.tx, sessionID, attachmentIDs)
		if err != nil {
			return err
		}
		data, err := json.Marshal(protocol.InboxEditedData{
			ItemID:      itemID,
			MessageID:   item.MessageID,
			Text:        text,
			Attachments: attachmentData(attachments),
		})
		if err != nil {
			return fmt.Errorf("state: encode inbox.edited: %w", err)
		}
		if _, err := w.append(ctx, sessionID, protocol.EventInboxEdited, protocol.EventVersion1, data,
			projections[eventKey{protocol.EventInboxEdited, protocol.EventVersion1}]); err != nil {
			return err
		}
		stored, err := readMessage(ctx, w.tx, item.MessageID)
		if err != nil {
			return err
		}
		stored.Attachments = attachments
		message = *stored
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &message, nil
}

// PromoteItem makes a pending item the next one the session delivers by
// appending inbox.promoted. A delivering or consumed item is ErrInboxState.
func (s *Store) PromoteItem(ctx context.Context, sessionID, itemID string) error {
	item, err := s.GetInboxItem(ctx, itemID)
	if err != nil {
		return err
	}
	if item.SessionID != sessionID {
		return fmt.Errorf("%w: inbox item", ErrNotFound)
	}
	if item.State != protocol.InboxStatePending {
		return fmt.Errorf("%w: %s is %s", ErrInboxState, itemID, item.State)
	}
	data, err := json.Marshal(protocol.InboxPromotedData{ItemID: itemID})
	if err != nil {
		return fmt.Errorf("state: encode inbox.promoted: %w", err)
	}
	_, err = s.Append(ctx, sessionID, protocol.EventInboxPromoted, protocol.EventVersion1, data)
	return err
}

// ReorderInbox applies the listed order to the session's pending items by
// appending inbox.reordered. Every named item must be pending in the session
// (ErrInboxState otherwise); unnamed items keep their relative order behind
// them.
func (s *Store) ReorderInbox(ctx context.Context, sessionID string, itemIDs []string) error {
	if len(itemIDs) == 0 {
		return nil
	}
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		for _, itemID := range itemIDs {
			item, err := readInboxItem(ctx, w.tx, itemID)
			if err != nil {
				return err
			}
			if item.SessionID != sessionID || item.State != protocol.InboxStatePending {
				return fmt.Errorf("%w: %s is not pending in this session", ErrInboxState, itemID)
			}
		}
		data, err := json.Marshal(protocol.InboxReorderedData{Items: itemIDs})
		if err != nil {
			return fmt.Errorf("state: encode inbox.reordered: %w", err)
		}
		_, err = w.append(ctx, sessionID, protocol.EventInboxReordered, protocol.EventVersion1, data,
			projections[eventKey{protocol.EventInboxReordered, protocol.EventVersion1}])
		return err
	})
	return err
}

// PauseInbox holds the session's queue by appending inbox.paused. A session
// with no pending items is left alone: the pause exists to protect queued
// work, and pausing an empty queue would wedge the next prompt until a
// resume nobody knows they owe.
func (s *Store) PauseInbox(ctx context.Context, sessionID string, reason protocol.InboxPauseReason) error {
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := s.readSession(ctx, w.tx, sessionID); err != nil {
			return err
		}
		var open int
		if err := w.tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM inbox_items WHERE session_id = ? AND state != 'consumed'`, sessionID,
		).Scan(&open); err != nil {
			return fmt.Errorf("state: count inbox: %w", err)
		}
		if open == 0 {
			return nil
		}
		data, err := json.Marshal(protocol.InboxPausedData{Reason: reason})
		if err != nil {
			return fmt.Errorf("state: encode inbox.paused: %w", err)
		}
		_, err = w.append(ctx, sessionID, protocol.EventInboxPaused, protocol.EventVersion1, data,
			projections[eventKey{protocol.EventInboxPaused, protocol.EventVersion1}])
		return err
	})
	return err
}

// ResumeInbox clears the session's queue pause by appending inbox.resumed.
// It is idempotent: resuming an unpaused session appends nothing.
func (s *Store) ResumeInbox(ctx context.Context, sessionID string) error {
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		session, err := s.readSession(ctx, w.tx, sessionID)
		if err != nil {
			return err
		}
		if !session.InboxPaused {
			return nil
		}
		data, err := json.Marshal(protocol.InboxResumedData{})
		if err != nil {
			return fmt.Errorf("state: encode inbox.resumed: %w", err)
		}
		_, err = w.append(ctx, sessionID, protocol.EventInboxResumed, protocol.EventVersion1, data,
			projections[eventKey{protocol.EventInboxResumed, protocol.EventVersion1}])
		return err
	})
	return err
}

// ClearPendingQueueItemsAndResume withdraws every pending queue-delivery item
// and releases the session's queue pause in one atomic batch (ZCode
// `heldQueueDisposition=clearQueueAndSend` + resume). Steer-delivery items are
// left alone, just as the queue panel only manages queue items. Returns the
// removed item IDs so the caller can release their in-memory edit locks.
func (s *Store) ClearPendingQueueItemsAndResume(ctx context.Context, sessionID string) ([]string, error) {
	var removed []string
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		session, err := s.readSession(ctx, w.tx, sessionID)
		if err != nil {
			return err
		}
		rows, err := w.tx.QueryContext(ctx,
			`SELECT id, message_id FROM inbox_items
			WHERE session_id = ? AND state = 'pending' AND delivery = 'queue'
			ORDER BY ord, created_ms, id`, sessionID)
		if err != nil {
			return fmt.Errorf("state: list queue items to clear: %w", err)
		}
		type pair struct{ id, messageID string }
		var pairs []pair
		for rows.Next() {
			var p pair
			if err := rows.Scan(&p.id, &p.messageID); err != nil {
				_ = rows.Close()
				return err
			}
			pairs = append(pairs, p)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, p := range pairs {
			data, err := json.Marshal(protocol.InboxRemovedData{ItemID: p.id, MessageID: p.messageID})
			if err != nil {
				return fmt.Errorf("state: encode inbox.removed: %w", err)
			}
			if _, err := w.append(ctx, sessionID, protocol.EventInboxRemoved, protocol.EventVersion1, data,
				projections[eventKey{protocol.EventInboxRemoved, protocol.EventVersion1}]); err != nil {
				return err
			}
			removed = append(removed, p.id)
		}
		if session.InboxPaused {
			data, err := json.Marshal(protocol.InboxResumedData{})
			if err != nil {
				return fmt.Errorf("state: encode inbox.resumed: %w", err)
			}
			if _, err := w.append(ctx, sessionID, protocol.EventInboxResumed, protocol.EventVersion1, data,
				projections[eventKey{protocol.EventInboxResumed, protocol.EventVersion1}]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return removed, nil
}

// InboxPaused reports whether the session's queue is holding its pending
// items. A missing session reads as not paused.
func (s *Store) InboxPaused(ctx context.Context, sessionID string) bool {
	var paused int
	if err := s.Read.QueryRowContext(ctx,
		`SELECT inbox_paused FROM sessions WHERE id = ?`, sessionID,
	).Scan(&paused); err != nil {
		return false
	}
	return paused != 0
}
