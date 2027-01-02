package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ijkzen/artemis/internal/todo"
	"github.com/ijkzen/artemis/protocol"
)

// Conversation errors, matched with errors.Is.
var (
	// ErrInboxFull reports an admission above the session's inbox cap.
	ErrInboxFull = errors.New("state: session inbox is full")
	// ErrIDConflict reports a client-supplied ID already used by a different
	// session or content type.
	ErrIDConflict = errors.New("state: ID conflicts with a different stored item")
	// ErrInboxState reports an inbox mutation an item's state refuses: a
	// delivering or consumed item cannot be removed, edited, promoted, or
	// reordered.
	ErrInboxState = errors.New("state: inbox item is not pending")
)

// DefaultInboxLimit is the provisional cap on pending and delivering inbox
// items per session. Configuration may lower it later (#49).
const DefaultInboxLimit = 100

// EventInput is one event to append. Data is the JSON payload.
type EventInput struct {
	Type    string
	Version int64
	Data    []byte
}

// Message is one conversation message, projected from the log. Attachments
// are the prompt parts that reference stored attachment metadata; the bytes
// never enter the log.
type Message struct {
	ID          string
	SessionID   string
	Role        protocol.MessageRole
	Text        string
	Status      protocol.MessageStatus
	Step        int64
	Usage       *protocol.UsageData
	Reasoning   []protocol.MessageReasoningData
	Attachments []Attachment
	CreatedMs   int64
	UpdatedMs   int64
	// Source is the server-authored origin: a slash-command ID, or
	// "automation:<runID>" for a scheduled automation prompt. Empty for an
	// ordinary prompt and for a child that only inherits the automation
	// mutation restriction.
	Source string
	// Notice, Description, and Metadata are server-authored notice fields
	// read from the creation event for session sync; they are not columns.
	Notice      string
	Description string
	Metadata    json.RawMessage
}

// InboxItem is one admitted prompt, projected from the log. ID and MessageID
// are the same msg_ identifier: the item is the user message it admitted.
// SourceType names a server-produced origin: a job or subagent completion,
// the command whose expansion became the prompt, or an automation run (and a
// child turn that inherits its mutation restriction). An ordinary user prompt
// has none.
type InboxItem struct {
	ID          string
	SessionID   string
	MessageID   string
	Delivery    protocol.InboxDelivery
	State       protocol.InboxState
	ExecutionID string
	SourceType  string
	SourceID    string
	// Ord orders the session's pending items ahead of their admission time:
	// a drag reorder and a promotion write it. Ties and zero-order items fall
	// back to created_ms, so a pre-reorder inbox reads as before.
	Ord       int64
	CreatedMs int64
}

// InboxSource names an inbox item's server-produced origin, such as the job
// whose completion it reports or the command whose expansion it carries.
type InboxSource struct {
	Type string
	ID   string
}

// InboxSourceCommand names an inbox item whose text the server produced by
// expanding a command template. Its ID is the command's path-derived ID.
const InboxSourceCommand = "command"

// InboxSourceAutomation names an inbox item admitted for a scheduled
// automation run, or a child session spawned during one. For a run prompt the
// ID is the protocol automation run ID; for a child only inheriting the
// mutation restriction the ID is empty.
const InboxSourceAutomation = "automation"

// Execution is one busy period, projected from its terminal facts.
type Execution struct {
	ID        string
	SessionID string
	Status    protocol.ExecutionStatus
	Reason    protocol.InterruptReason
	Code      string
	Message   string
	StartedMs int64
	EndedMs   int64
}

// SessionState is one consistent sync read: the session, its messages, its
// open inbox, its todo list, its compaction records, its latest execution, and
// the watermark its state is valid to. Legacy sessions.revert_json is not part
// of live sync state.
type SessionState struct {
	Session         *Session
	Watermark       int64
	Messages        []Message
	Inbox           []InboxItem
	Todos           []todo.Item
	Compactions     []Compaction
	WorktreeMarkers []WorktreeMarker
	Execution       *Execution
}

// AppendBatch records several durable events for one session in a single
// immediate transaction. Either every event and projection is stored or none
// is. The stored events are published after the commit, in order.
func (s *Store) AppendBatch(ctx context.Context, sessionID string, inputs ...EventInput) ([]Event, error) {
	return s.appendBatch(ctx, sessionID, false, false, inputs...)
}

// AppendClaimedBatch appends inputs and records the session's durable execution
// claim in the same transaction: an execution claim is atomic with its
// execution.started event. An existing claim keeps its original claimed_ms and
// resume_attempts.
func (s *Store) AppendClaimedBatch(ctx context.Context, sessionID string, inputs ...EventInput) ([]Event, error) {
	return s.appendBatch(ctx, sessionID, true, false, inputs...)
}

// AppendReleasingBatch appends inputs and releases the session's execution
// claim (resetting its resume counter) in the same transaction, so a terminal
// event and claim release commit or roll back together.
func (s *Store) AppendReleasingBatch(ctx context.Context, sessionID string, inputs ...EventInput) ([]Event, error) {
	return s.appendBatch(ctx, sessionID, false, true, inputs...)
}

func (s *Store) appendBatch(ctx context.Context, sessionID string, claim, releaseClaim bool, inputs ...EventInput) ([]Event, error) {
	if len(inputs) == 0 && !claim && !releaseClaim {
		return nil, nil
	}
	projected := make([]projection, len(inputs))
	for i, input := range inputs {
		if len(input.Data) > MaxEventDataBytes {
			return nil, fmt.Errorf("%w: %d bytes, limit %d", ErrEventDataTooLarge, len(input.Data), MaxEventDataBytes)
		}
		p, ok := projections[eventKey{input.Type, input.Version}]
		if !ok {
			return nil, fmt.Errorf("%w: %s version %d", ErrUnknownEvent, input.Type, input.Version)
		}
		projected[i] = p
	}

	var events []Event
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		events = make([]Event, 0, len(inputs))
		for i, input := range inputs {
			event, err := w.append(ctx, sessionID, input.Type, input.Version, input.Data, projected[i])
			if err != nil {
				return err
			}
			events = append(events, event)
		}
		if claim {
			if err := claimExecutionTx(ctx, w.tx, sessionID); err != nil {
				return err
			}
		}
		if releaseClaim {
			if err := releaseExecutionClaimTx(ctx, w.tx, sessionID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

// Prompt is one user prompt to admit. ClientID is optional and makes the
// admission idempotent; AttachmentIDs name attachments already uploaded for
// the same session, in part order. Source names the origin of a prompt the
// server expanded or authored; an ordinary user prompt leaves it empty.
type Prompt struct {
	ClientID      string
	Text          string
	Delivery      protocol.InboxDelivery
	AttachmentIDs []string
	Source        InboxSource
}

// AdmitPrompt admits a user prompt into the session's durable inbox and
// returns the user message and its inbox item. A non-empty clientID makes the
// call idempotent within the session: a repeated call with the same ID returns
// the stored message and item. Reusing it for another session or content type
// returns ErrIDConflict. An open inbox at inboxLimit returns ErrInboxFull; a
// non-positive limit means no cap.
func (s *Store) AdmitPrompt(ctx context.Context, sessionID string, prompt Prompt, inboxLimit int) (*Message, *InboxItem, error) {
	delivery := prompt.Delivery
	if delivery != protocol.InboxDeliverySteer && delivery != protocol.InboxDeliveryQueue {
		return nil, nil, fmt.Errorf("state: admit prompt: unknown delivery %q", delivery)
	}
	clientID := prompt.ClientID
	if clientID != "" && !protocol.ValidID(clientID) {
		return nil, nil, fmt.Errorf("%w: %q is not a prefixed ID", ErrIDConflict, clientID)
	}
	if clientID != "" && !strings.HasPrefix(clientID, protocol.PrefixMessage) {
		return nil, nil, fmt.Errorf("%w: prompt IDs use the msg_ prefix", ErrIDConflict)
	}

	var message Message
	var item InboxItem
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := s.readSession(ctx, w.tx, sessionID); err != nil {
			return err
		}

		if clientID != "" {
			existing, err := readMessage(ctx, w.tx, clientID)
			switch {
			case err == nil:
				if existing.SessionID != sessionID || existing.Role != protocol.MessageRoleUser {
					return fmt.Errorf("%w: %s already names another message", ErrIDConflict, clientID)
				}
				existingItem, err := readInboxItem(ctx, w.tx, clientID)
				if err != nil {
					return fmt.Errorf("%w: %s names a message with no inbox item", ErrIDConflict, clientID)
				}
				attachments, err := readMessageAttachments(ctx, w.tx, sessionID, clientID)
				if err != nil {
					return err
				}
				existing.Attachments = attachments
				message, item = *existing, *existingItem
				return nil
			case !errors.Is(err, ErrNotFound):
				return err
			}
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

		attachments, err := readAttachments(ctx, w.tx, sessionID, prompt.AttachmentIDs)
		if err != nil {
			return err
		}

		id := clientID
		if id == "" {
			id = protocol.NewID(protocol.PrefixMessage)
		}
		messageSource := prompt.Source.ID
		if prompt.Source.Type == InboxSourceAutomation && prompt.Source.ID != "" {
			messageSource = protocol.AutomationMessageSourcePrefix + prompt.Source.ID
		}
		created, err := json.Marshal(protocol.MessageCreatedData{
			MessageID:   id,
			Role:        protocol.MessageRoleUser,
			Text:        prompt.Text,
			Attachments: attachmentData(attachments),
			Source:      messageSource,
		})
		if err != nil {
			return fmt.Errorf("state: encode message.created: %w", err)
		}
		enqueued, err := json.Marshal(protocol.InboxEnqueuedData{
			ItemID:     id,
			MessageID:  id,
			Delivery:   delivery,
			SourceType: prompt.Source.Type,
			SourceID:   prompt.Source.ID,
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

		// Read the projections back so the response is exactly what a reader
		// sees, including the timestamps the events carried.
		stored, err := readMessage(ctx, w.tx, id)
		if err != nil {
			return err
		}
		stored.Attachments = attachments
		storedItem, err := readInboxItem(ctx, w.tx, id)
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

// AdmitNoteOption customizes the message.created payload written by AdmitNote
// and AdmitBackgroundNotification.
type AdmitNoteOption func(*admitNoteConfig)

type admitNoteConfig struct {
	notice      string
	description string
	metadata    json.RawMessage
}

// WithMessageNotice marks the admitted message as a server-authored notice
// with a short display summary and optional JSON-marshaled metadata.
func WithMessageNotice(notice, description string, metadata any) AdmitNoteOption {
	return func(cfg *admitNoteConfig) {
		cfg.notice = notice
		cfg.description = description
		if metadata != nil {
			if raw, err := json.Marshal(metadata); err == nil {
				cfg.metadata = raw
			}
		}
	}
}

func admitNoticeFields(opts []AdmitNoteOption) (notice, description string, metadata json.RawMessage) {
	var cfg admitNoteConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg.notice, cfg.description, cfg.metadata
}

// AdmitNote appends a server-authored user message and admits it with the
// given delivery. It is how a background job completion reaches the session
// inbox: the text is durable, the job itself is memory-only. A non-positive
// inboxLimit disables the cap.
func (s *Store) AdmitNote(ctx context.Context, sessionID, text string, delivery protocol.InboxDelivery, source InboxSource, inboxLimit int, opts ...AdmitNoteOption) (*Message, *InboxItem, error) {
	if delivery != protocol.InboxDeliverySteer && delivery != protocol.InboxDeliveryQueue {
		return nil, nil, fmt.Errorf("state: admit note: unknown delivery %q", delivery)
	}
	notice, description, metadata := admitNoticeFields(opts)
	var message Message
	var item InboxItem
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
		if inboxLimit > 0 && open >= inboxLimit {
			return fmt.Errorf("%w: %d open items, limit %d", ErrInboxFull, open, inboxLimit)
		}

		id := protocol.NewID(protocol.PrefixMessage)
		created, err := json.Marshal(protocol.MessageCreatedData{
			MessageID:   id,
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
			ItemID:     id,
			MessageID:  id,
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
		stored, err := readMessage(ctx, w.tx, id)
		if err != nil {
			return err
		}
		storedItem, err := readInboxItem(ctx, w.tx, id)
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

// pendingOrder is the queue's read order: an explicit ord first, then the
// admission order.
const pendingOrder = ` ORDER BY ord, created_ms, id`

// NextPendingItem returns the session's oldest pending inbox item, or an
// error wrapping ErrNotFound when the inbox has none.
func (s *Store) NextPendingItem(ctx context.Context, sessionID string) (*InboxItem, error) {
	return scanInboxItem(s.Read.QueryRowContext(ctx, inboxSelect+`
		WHERE session_id = ? AND state = 'pending'`+pendingOrder+` LIMIT 1`, sessionID))
}

// NextPendingSteer returns the session's oldest pending steer item, or an
// error wrapping ErrNotFound when no steer is waiting.
func (s *Store) NextPendingSteer(ctx context.Context, sessionID string) (*InboxItem, error) {
	return scanInboxItem(s.Read.QueryRowContext(ctx, inboxSelect+`
		WHERE session_id = ? AND state = 'pending' AND delivery = 'steer'`+pendingOrder+` LIMIT 1`, sessionID))
}

// ListPendingItems returns the session's pending items in the queue's order.
func (s *Store) ListPendingItems(ctx context.Context, sessionID string) ([]InboxItem, error) {
	rows, err := s.Read.QueryContext(ctx, inboxSelect+`
		WHERE session_id = ? AND state = 'pending'`+pendingOrder, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: list pending items: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanInboxItems(rows)
}

// ListInbox returns the session's pending and delivering items, oldest first.
func (s *Store) ListInbox(ctx context.Context, sessionID string) ([]InboxItem, error) {
	rows, err := s.Read.QueryContext(ctx, inboxSelect+`
		WHERE session_id = ? AND state != 'consumed'`+pendingOrder, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: list inbox: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanInboxItems(rows)
}

// GetInboxItem returns one inbox item by ID.
func (s *Store) GetInboxItem(ctx context.Context, id string) (*InboxItem, error) {
	return scanInboxItem(s.Read.QueryRowContext(ctx, inboxSelect+` WHERE id = ?`, id))
}

// ListMessages returns every message of the session, oldest first, with its
// attachment metadata.
func (s *Store) ListMessages(ctx context.Context, sessionID string) ([]Message, error) {
	messages, err := listMessages(ctx, s.Read, sessionID)
	if err != nil {
		return nil, err
	}
	attachments, err := messageAttachments(ctx, s.Read, sessionID)
	if err != nil {
		return nil, err
	}
	attachMessages(messages, attachments)
	return messages, nil
}

// listMessages reads the message rows without their attachments.
func listMessages(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, sessionID string) ([]Message, error) {
	rows, err := q.QueryContext(ctx, messageSelect+`
		WHERE session_id = ? ORDER BY created_ms, id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: list messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanMessages(rows)
}

// attachMessages assigns each message the attachments keyed by its ID.
func attachMessages(messages []Message, attachments map[string][]Attachment) {
	for i := range messages {
		messages[i].Attachments = attachments[messages[i].ID]
	}
}

// GetMessage returns one message by ID, with its attachment metadata.
func (s *Store) GetMessage(ctx context.Context, id string) (*Message, error) {
	message, err := readMessage(ctx, s.Read, id)
	if err != nil {
		return nil, err
	}
	attachments, err := readMessageAttachments(ctx, s.Read, message.SessionID, message.ID)
	if err != nil {
		return nil, err
	}
	message.Attachments = attachments
	return message, nil
}

// LatestExecution returns the session's newest execution, running or ended.
// It returns an error wrapping ErrNotFound when the session has never run.
func (s *Store) LatestExecution(ctx context.Context, sessionID string) (*Execution, error) {
	return scanExecution(s.Read.QueryRowContext(ctx, executionSelect+`
		WHERE session_id = ? ORDER BY started_ms DESC, id DESC LIMIT 1`, sessionID))
}

// SessionState performs the session's sync read in one read transaction, so
// the session, messages, inbox, execution, and watermark come from one
// snapshot.
func (s *Store) SessionState(ctx context.Context, sessionID string) (*SessionState, error) {
	tx, err := s.Read.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("state: begin sync read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var out SessionState
	var session Session
	err = tx.QueryRowContext(ctx, `
		SELECT s.id, s.workspace_id, COALESCE(s.parent_id, ''), s.directory, s.title,
		       s.agent_id, s.depth, s.status, s.inbox_paused, s.inbox_pause_reason,
		       s.created_ms, s.updated_ms, s.model, s.model_override,
		       (SELECT COALESCE(MAX(seq), 0) FROM events WHERE session_id = s.id)
		FROM sessions s WHERE s.id = ?`, sessionID,
	).Scan(&session.ID, &session.WorkspaceID, &session.ParentID, &session.Directory,
		&session.Title, &session.AgentID, &session.Depth, &session.Status,
		&session.InboxPaused, &session.InboxPauseReason,
		&session.CreatedMs, &session.UpdatedMs, &session.Model, &session.ModelOverride, &out.Watermark)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: session %s", ErrNotFound, sessionID)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read session sync: %w", err)
	}
	session.WorktreeRoot = worktreeRootOf(ctx, tx, session.ID, s.SchemaVersion)
	out.Session = &session

	messageRows, err := tx.QueryContext(ctx, messageSelect+`
		WHERE session_id = ? ORDER BY created_ms, id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: read sync messages: %w", err)
	}
	out.Messages, err = scanMessages(messageRows)
	_ = messageRows.Close()
	if err != nil {
		return nil, err
	}
	attachments, err := messageAttachments(ctx, tx, sessionID)
	if err != nil {
		return nil, err
	}
	attachMessages(out.Messages, attachments)
	if err := attachMessageNotices(ctx, tx, sessionID, out.Watermark, out.Messages); err != nil {
		return nil, err
	}

	inboxRows, err := tx.QueryContext(ctx, inboxSelect+`
		WHERE session_id = ? AND state != 'consumed'
		ORDER BY created_ms, id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: read sync inbox: %w", err)
	}
	out.Inbox, err = scanInboxItems(inboxRows)
	_ = inboxRows.Close()
	if err != nil {
		return nil, err
	}

	out.Todos, err = listTodos(ctx, tx, sessionID)
	if err != nil {
		return nil, err
	}

	out.Compactions, err = listCompactions(ctx, tx, sessionID)
	if err != nil {
		return nil, err
	}

	out.WorktreeMarkers, err = listWorktreeMarkers(ctx, tx, sessionID)
	if err != nil {
		return nil, err
	}

	latest, err := scanExecution(tx.QueryRowContext(ctx, executionSelect+`
		WHERE session_id = ? ORDER BY started_ms DESC, id DESC LIMIT 1`, sessionID))
	if err == nil {
		out.Execution = latest
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	return &out, nil
}

// OpenExecutions returns every execution still running, across sessions. Crash
// recovery reconciles them to server_restarted.
func (s *Store) OpenExecutions(ctx context.Context) ([]Execution, error) {
	rows, err := s.Read.QueryContext(ctx, executionSelect+`
		WHERE status = 'running' ORDER BY session_id, started_ms, id`)
	if err != nil {
		return nil, fmt.Errorf("state: list open executions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanExecutions(rows)
}

// DeliveringItems returns every inbox item whose turn was in progress, across
// sessions. Crash recovery returns them to pending without dispatching them.
func (s *Store) DeliveringItems(ctx context.Context) ([]InboxItem, error) {
	rows, err := s.Read.QueryContext(ctx, inboxSelect+`
		WHERE state = 'delivering' ORDER BY session_id, created_ms, id`)
	if err != nil {
		return nil, fmt.Errorf("state: list delivering items: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanInboxItems(rows)
}

// StreamingMessages returns every assistant message still marked streaming,
// across sessions. Crash recovery closes them with the text it has, which is
// empty because token deltas are never stored.
func (s *Store) StreamingMessages(ctx context.Context) ([]Message, error) {
	rows, err := s.Read.QueryContext(ctx, messageSelect+`
		WHERE status = 'streaming' ORDER BY session_id, created_ms, id`)
	if err != nil {
		return nil, fmt.Errorf("state: list streaming messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanMessages(rows)
}

const messageSelect = `
	SELECT id, session_id, role, text, status, step,
	       input_tokens, output_tokens, reasoning_tokens, cache_read_tokens, cache_write_tokens,
	       usage_reported, total_tokens, non_cached_input_tokens, cost_usd, usage_source,
	       provider_id, model_id, variant,
	       reasoning_json, created_ms, updated_ms, source
	FROM messages`

const inboxSelect = `
	SELECT id, session_id, message_id, delivery, state, COALESCE(execution_id, ''),
	       COALESCE(source_type, ''), COALESCE(source_id, ''), ord, created_ms
	FROM inbox_items`

const executionSelect = `
	SELECT id, session_id, status, COALESCE(reason, ''), COALESCE(code, ''), COALESCE(message, ''),
	       started_ms, COALESCE(ended_ms, 0)
	FROM executions`

func readMessage(ctx context.Context, q queryRower, id string) (*Message, error) {
	return scanMessage(q.QueryRowContext(ctx, messageSelect+` WHERE id = ?`, id))
}

func readInboxItem(ctx context.Context, q queryRower, id string) (*InboxItem, error) {
	return scanInboxItem(q.QueryRowContext(ctx, inboxSelect+` WHERE id = ?`, id))
}

type scanner interface {
	Scan(dest ...any) error
}

func scanMessage(row scanner) (*Message, error) {
	var m Message
	var usageReported int64
	var usage protocol.UsageData
	var cost string
	var reasoning string
	err := row.Scan(&m.ID, &m.SessionID, &m.Role, &m.Text, &m.Status, &m.Step,
		&usage.InputTokens, &usage.OutputTokens, &usage.ReasoningTokens,
		&usage.CacheReadTokens, &usage.CacheWriteTokens, &usageReported,
		&usage.TotalTokens, &usage.NonCachedInputTokens, &cost, &usage.Source,
		&usage.ProviderID, &usage.ModelID, &usage.Variant,
		&reasoning, &m.CreatedMs, &m.UpdatedMs, &m.Source)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: message", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read message: %w", err)
	}
	if usageReported != 0 {
		if cost != "" {
			usage.CostUSD = &cost
		}
		m.Usage = &usage
	}
	if reasoning != "" {
		if err := json.Unmarshal([]byte(reasoning), &m.Reasoning); err != nil {
			return nil, fmt.Errorf("state: decode message reasoning: %w", err)
		}
	}
	return &m, nil
}

func scanMessages(rows *sql.Rows) ([]Message, error) {
	var messages []Message
	for rows.Next() {
		message, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		messages = append(messages, *message)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read messages: %w", err)
	}
	return messages, nil
}

func scanInboxItem(row scanner) (*InboxItem, error) {
	var item InboxItem
	err := row.Scan(&item.ID, &item.SessionID, &item.MessageID, &item.Delivery, &item.State,
		&item.ExecutionID, &item.SourceType, &item.SourceID, &item.Ord, &item.CreatedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: inbox item", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read inbox item: %w", err)
	}
	return &item, nil
}

func scanInboxItems(rows *sql.Rows) ([]InboxItem, error) {
	var items []InboxItem
	for rows.Next() {
		item, err := scanInboxItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read inbox items: %w", err)
	}
	return items, nil
}

func scanExecution(row scanner) (*Execution, error) {
	var e Execution
	err := row.Scan(&e.ID, &e.SessionID, &e.Status, &e.Reason, &e.Code, &e.Message, &e.StartedMs, &e.EndedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: execution", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read execution: %w", err)
	}
	return &e, nil
}

func scanExecutions(rows *sql.Rows) ([]Execution, error) {
	var executions []Execution
	for rows.Next() {
		execution, err := scanExecution(rows)
		if err != nil {
			return nil, err
		}
		executions = append(executions, *execution)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read executions: %w", err)
	}
	return executions, nil
}
