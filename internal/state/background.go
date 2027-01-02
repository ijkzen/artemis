package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ijkzen/artemis/protocol"
)

// backgroundSchemaVersion is the migration that created
// background_notifications.
const backgroundSchemaVersion = 34

// maxBackgroundOutputBytes bounds persisted background output so the recovery
// text fits comfortably in one message.created event payload.
const maxBackgroundOutputBytes = 128 << 10

// BackgroundKind names the kind of background work a notification reports.
type BackgroundKind string

// Background kinds.
const (
	BackgroundKindShell    BackgroundKind = "shell"
	BackgroundKindSubagent BackgroundKind = "subagent"
)

// BackgroundStatus is a background job's persisted lifecycle state. It follows
// OpenCode V2's Background status vocabulary.
type BackgroundStatus string

// Background statuses.
const (
	BackgroundStatusRunning   BackgroundStatus = "running"
	BackgroundStatusCompleted BackgroundStatus = "completed"
	BackgroundStatusError     BackgroundStatus = "error"
	BackgroundStatusCancelled BackgroundStatus = "cancelled"
)

// BackgroundNotification is one durable marker for a background completion
// notification that has not been admitted to its target session yet.
// NotificationID is a msg_-prefixed ID used both as the marker key and as the
// admitted message and inbox item ID. SessionID is the target session (the
// shell's session or the subagent's parent); ParentID and ChildID name the
// subagent relationship and are empty for shell rows.
type BackgroundNotification struct {
	NotificationID string
	JobID          string
	Kind           BackgroundKind
	SessionID      string
	ParentID       string
	ChildID        string
	Agent          string
	Command        string
	Description    string
	Status         BackgroundStatus
	Output         string
	Error          string
	CreatedMs      int64
	UpdatedMs      int64
}

func validBackgroundKind(kind BackgroundKind) bool {
	return kind == BackgroundKindShell || kind == BackgroundKindSubagent
}

func validBackgroundStatus(status BackgroundStatus) bool {
	switch status {
	case BackgroundStatusRunning, BackgroundStatusCompleted, BackgroundStatusError, BackgroundStatusCancelled:
		return true
	default:
		return false
	}
}

// BoundBackgroundOutput caps persisted background output at a valid UTF-8
// boundary within maxBackgroundOutputBytes.
func BoundBackgroundOutput(text string) string {
	if len(text) > maxBackgroundOutputBytes {
		text = text[:maxBackgroundOutputBytes]
		for !utf8.ValidString(text) && len(text) > 0 {
			text = text[:len(text)-1]
		}
	}
	return text
}

// PutBackgroundNotification inserts or replaces one recoverable background
// marker. Callers persist status=running before exposing the background work.
func (s *Store) PutBackgroundNotification(ctx context.Context, rec BackgroundNotification) error {
	if s.SchemaVersion < backgroundSchemaVersion {
		return nil
	}
	if rec.NotificationID == "" || rec.JobID == "" || rec.SessionID == "" ||
		!validBackgroundKind(rec.Kind) || !validBackgroundStatus(rec.Status) {
		return fmt.Errorf("state: put background notification: incomplete record")
	}
	created := rec.CreatedMs
	if created == 0 {
		created = nowMs()
	}
	updated := rec.UpdatedMs
	if updated == 0 {
		updated = nowMs()
	}
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		_, err := w.tx.ExecContext(ctx, `
			INSERT INTO background_notifications (
				notification_id, job_id, kind, session_id, parent_id, child_id,
				agent, command, description, status, output, error, created_ms, updated_ms
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(notification_id) DO UPDATE SET
				job_id = excluded.job_id,
				kind = excluded.kind,
				session_id = excluded.session_id,
				parent_id = excluded.parent_id,
				child_id = excluded.child_id,
				agent = excluded.agent,
				command = excluded.command,
				description = excluded.description,
				status = excluded.status,
				output = excluded.output,
				error = excluded.error,
				updated_ms = excluded.updated_ms`,
			rec.NotificationID, rec.JobID, string(rec.Kind), rec.SessionID,
			nullableString(rec.ParentID), nullableString(rec.ChildID),
			rec.Agent, rec.Command, rec.Description, string(rec.Status),
			BoundBackgroundOutput(rec.Output), BoundBackgroundOutput(rec.Error),
			created, updated,
		)
		if err != nil {
			return fmt.Errorf("state: put background notification: %w", err)
		}
		return nil
	})
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// UpdateBackgroundNotification persists a background marker's current status
// and bounded result. It returns ErrNotFound when the marker is already gone
// (already admitted or cascade-deleted with its session).
func (s *Store) UpdateBackgroundNotification(ctx context.Context, notificationID string, status BackgroundStatus, output, errText string) error {
	if s.SchemaVersion < backgroundSchemaVersion {
		return nil
	}
	if !validBackgroundStatus(status) {
		return fmt.Errorf("state: update background notification: unknown status %q", status)
	}
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		result, err := w.tx.ExecContext(ctx, `
			UPDATE background_notifications
			SET status = ?, output = ?, error = ?, updated_ms = ?
			WHERE notification_id = ?`,
			string(status), BoundBackgroundOutput(output), BoundBackgroundOutput(errText),
			nowMs(), notificationID)
		if err != nil {
			return err
		}
		return requireRow(result, notificationID)
	})
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: background notification %s", ErrNotFound, notificationID)
	}
	if err != nil {
		return fmt.Errorf("state: update background notification: %w", err)
	}
	return nil
}

const backgroundSelect = `
	SELECT notification_id, job_id, kind, session_id, COALESCE(parent_id, ''),
	       COALESCE(child_id, ''), agent, command, description, status,
	       output, error, created_ms, updated_ms
	FROM background_notifications`

func scanBackgroundNotification(row interface{ Scan(...any) error }) (BackgroundNotification, error) {
	var rec BackgroundNotification
	var kind, status string
	err := row.Scan(&rec.NotificationID, &rec.JobID, &kind, &rec.SessionID,
		&rec.ParentID, &rec.ChildID, &rec.Agent, &rec.Command, &rec.Description,
		&status, &rec.Output, &rec.Error, &rec.CreatedMs, &rec.UpdatedMs)
	rec.Kind = BackgroundKind(kind)
	rec.Status = BackgroundStatus(status)
	return rec, err
}

// BackgroundNotification returns one marker by ID, or ErrNotFound.
func (s *Store) BackgroundNotification(ctx context.Context, notificationID string) (*BackgroundNotification, error) {
	if s.SchemaVersion < backgroundSchemaVersion {
		return nil, fmt.Errorf("%w: background notification %s", ErrNotFound, notificationID)
	}
	rec, err := scanBackgroundNotification(s.Read.QueryRowContext(ctx,
		backgroundSelect+` WHERE notification_id = ?`, notificationID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: background notification %s", ErrNotFound, notificationID)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read background notification: %w", err)
	}
	return &rec, nil
}

// ListBackgroundNotifications returns every pending background marker with
// shell markers before subagent markers, then in creation order.
func (s *Store) ListBackgroundNotifications(ctx context.Context) ([]BackgroundNotification, error) {
	if s.SchemaVersion < backgroundSchemaVersion {
		return nil, nil
	}
	rows, err := s.Read.QueryContext(ctx, backgroundSelect+`
		ORDER BY CASE WHEN kind = 'shell' THEN 0 ELSE 1 END, created_ms, notification_id`)
	if err != nil {
		return nil, fmt.Errorf("state: list background notifications: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]BackgroundNotification, 0)
	for rows.Next() {
		rec, err := scanBackgroundNotification(rows)
		if err != nil {
			return nil, fmt.Errorf("state: scan background notification: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list background notifications: %w", err)
	}
	return out, nil
}

// RecoverableBackgroundChildIDs returns child session IDs whose running
// background subagent marker has a matching parent/child session relationship.
// Only these child claims survive the restart orphan sweep.
func (s *Store) RecoverableBackgroundChildIDs(ctx context.Context) ([]string, error) {
	if s.SchemaVersion < backgroundSchemaVersion {
		return nil, nil
	}
	rows, err := s.Read.QueryContext(ctx, `
		SELECT DISTINCT n.child_id
		FROM background_notifications n
		JOIN sessions c ON c.id = n.child_id
		JOIN sessions p ON p.id = n.parent_id
		WHERE n.kind = 'subagent' AND n.status = 'running'
		  AND n.child_id IS NOT NULL AND n.parent_id IS NOT NULL
		  AND c.parent_id = n.parent_id
		ORDER BY n.child_id`)
	if err != nil {
		return nil, fmt.Errorf("state: list recoverable background children: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("state: scan recoverable background child: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list recoverable background children: %w", err)
	}
	return ids, nil
}

// DeleteBackgroundNotification removes one marker without admitting anything.
// It is idempotent.
func (s *Store) DeleteBackgroundNotification(ctx context.Context, notificationID string) error {
	if s.SchemaVersion < backgroundSchemaVersion {
		return nil
	}
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		_, err := w.tx.ExecContext(ctx,
			`DELETE FROM background_notifications WHERE notification_id = ?`, notificationID)
		return err
	})
	if err != nil {
		return fmt.Errorf("state: delete background notification: %w", err)
	}
	return nil
}

// AdmitBackgroundNotification durably admits one server-authored note and
// deletes its background notification marker in the SAME transaction. The
// message and inbox item use notificationID as their ID, so a repeated call
// after commit (or with a marker left behind) never admits a second copy.
// On any failure — session deleted, inbox full, or a failed marker delete —
// the transaction rolls back: no message or inbox row is stored and the marker
// remains for a later retry or restart.
func (s *Store) AdmitBackgroundNotification(ctx context.Context, sessionID, notificationID, text string, delivery protocol.InboxDelivery, source InboxSource, inboxLimit int, opts ...AdmitNoteOption) (*Message, *InboxItem, error) {
	if delivery != protocol.InboxDeliverySteer && delivery != protocol.InboxDeliveryQueue {
		return nil, nil, fmt.Errorf("state: admit background notification: unknown delivery %q", delivery)
	}
	if !strings.HasPrefix(notificationID, protocol.PrefixMessage) || !protocol.ValidID(notificationID) {
		return nil, nil, fmt.Errorf("%w: %q is not a msg_ ID", ErrIDConflict, notificationID)
	}
	if s.SchemaVersion < backgroundSchemaVersion {
		return s.AdmitNote(ctx, sessionID, text, delivery, source, inboxLimit, opts...)
	}

	var message Message
	var item InboxItem
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := s.readSession(ctx, w.tx, sessionID); err != nil {
			return err
		}

		existing, err := readMessage(ctx, w.tx, notificationID)
		if err == nil {
			if existing.SessionID != sessionID || existing.Role != protocol.MessageRoleUser {
				return fmt.Errorf("%w: %s already names another message", ErrIDConflict, notificationID)
			}
			existingItem, err := readInboxItem(ctx, w.tx, notificationID)
			if err != nil {
				return err
			}
			if _, err := w.tx.ExecContext(ctx,
				`DELETE FROM background_notifications WHERE notification_id = ?`, notificationID); err != nil {
				return err
			}
			message, item = *existing, *existingItem
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}

		var open int
		if err := w.tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM inbox_items WHERE session_id = ? AND state != 'consumed'`, sessionID,
		).Scan(&open); err != nil {
			return fmt.Errorf("state: count inbox: %w", err)
		}
		if inboxLimit > 0 && open >= inboxLimit {
			return fmt.Errorf("%w: %d open items, limit %d", ErrInboxFull, open, inboxLimit)
		}

		notice, description, metadata := admitNoticeFields(opts)
		created, err := json.Marshal(protocol.MessageCreatedData{
			MessageID:   notificationID,
			Role:        protocol.MessageRoleUser,
			Text:        text,
			Notice:      notice,
			Description: description,
			Metadata:    metadata,
		})
		if err != nil {
			return fmt.Errorf("state: encode message.created: %w", err)
		}
		enqueued, err := json.Marshal(protocol.InboxEnqueuedData{
			ItemID:     notificationID,
			MessageID:  notificationID,
			Delivery:   delivery,
			SourceType: source.Type,
			SourceID:   source.ID,
		})
		if err != nil {
			return fmt.Errorf("state: encode inbox.enqueued: %w", err)
		}
		if _, err := w.append(ctx, sessionID, protocol.EventMessageCreated, protocol.EventVersion1, created,
			projections[eventKey{protocol.EventMessageCreated, protocol.EventVersion1}]); err != nil {
			return err
		}
		if _, err := w.append(ctx, sessionID, protocol.EventInboxEnqueued, protocol.EventVersion1, enqueued,
			projections[eventKey{protocol.EventInboxEnqueued, protocol.EventVersion1}]); err != nil {
			return err
		}
		// Clearing the marker shares this transaction with admission: an error
		// here rolls back both message and inbox events.
		if _, err := w.tx.ExecContext(ctx,
			`DELETE FROM background_notifications WHERE notification_id = ?`, notificationID); err != nil {
			return fmt.Errorf("state: clear background notification: %w", err)
		}

		stored, err := readMessage(ctx, w.tx, notificationID)
		if err != nil {
			return err
		}
		storedItem, err := readInboxItem(ctx, w.tx, notificationID)
		if err != nil {
			return err
		}
		message, item = *stored, *storedItem
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return &message, &item, nil
}
