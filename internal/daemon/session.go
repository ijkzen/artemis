package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/todo"
	"github.com/ijkzen/artemis/protocol"
)

// CreateSession implements POST /api/v1/sessions.
func (h *Handler) CreateSession(ctx context.Context, req *protocol.CreateSessionRequest) (*protocol.Session, error) {
	workspaceID := string(req.WorkspaceID)
	if !protocol.IsLooseWorkspace(workspaceID) {
		// Gate on primary root availability (and lazily initialize a 0-root
		// project's default directory) before creating any session row.
		if _, err := h.prepareProjectDirectory(ctx, workspaceID); err != nil {
			return nil, err
		}
	}
	session, err := h.store.CreateSession(ctx, workspaceID, req.Title.Or(""))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	// Seed the project's last manually chosen model+level pair once, into this
	// new session's own session.model. Existing sessions are never touched.
	if workspace, wsErr := h.store.GetWorkspace(ctx, string(req.WorkspaceID)); wsErr == nil && workspace.Model != "" {
		if seeded, seedErr := h.store.SetSessionModel(ctx, session.ID, workspace.Model); seedErr != nil {
			return nil, seedErr
		} else {
			session = seeded
		}
	}
	return toSession(session), nil
}

// ListSessions implements GET /api/v1/sessions.
func (h *Handler) ListSessions(ctx context.Context, params protocol.ListSessionsParams) (*protocol.SessionList, error) {
	sessions, next, err := h.store.ListSessions(ctx,
		string(params.WorkspaceID.Or("")), params.Cursor.Or(""), params.Limit.Or(defaultPageLimit))
	if errors.Is(err, state.ErrInvalidCursor) {
		return nil, invalidCursor()
	}
	if err != nil {
		return nil, err
	}
	list := &protocol.SessionList{Items: make([]protocol.Session, len(sessions))}
	for i := range sessions {
		list.Items[i] = *toSession(&sessions[i])
	}
	if next != "" {
		list.NextCursor = protocol.NewOptString(next)
	}
	return list, nil
}

// GetSession implements GET /api/v1/sessions/{id}.
func (h *Handler) GetSession(ctx context.Context, params protocol.GetSessionParams) (*protocol.Session, error) {
	session, err := h.store.GetSession(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	return toSession(session), nil
}

// UpdateSession implements PATCH /api/v1/sessions/{id}. A body with neither a
// title, a model, nor an agent is invalid. A model selection is validated
// against the merged catalog and an agent against the workspace's definitions
// before the durable event is appended.
func (h *Handler) UpdateSession(ctx context.Context, req *protocol.UpdateSessionRequest, params protocol.UpdateSessionParams) (*protocol.Session, error) {
	sessionID := string(params.ID)
	session, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	childPinned := session.ModelOverride
	if !req.Title.Set && !req.Model.Set && !req.Agent.Set {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "title, model, or agent is required")
	}
	if req.Agent.Set {
		agent := req.Agent.Value
		if agent != "" && h.contexts != nil {
			set, err := h.contexts.Definitions(ctx, session.WorkspaceID)
			if err != nil {
				return nil, notFound(err, "workspace_not_found", "workspace not found")
			}
			if _, known := set.Agents[agent]; !known {
				return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
					"agent_unavailable", "agent is unavailable")
			}
		}
	}
	if req.Model.Set {
		if err := h.validateModelSelection(ctx, session.WorkspaceID, req.Model.Value); err != nil {
			return nil, err
		}
	}
	if req.Title.Set {
		if session, err = h.store.RenameSession(ctx, sessionID, req.Title.Value); err != nil {
			return nil, notFound(err, "session_not_found", "session not found")
		}
	}
	if req.Model.Set {
		if session, err = h.store.SetSessionModel(ctx, sessionID, req.Model.Value); err != nil {
			return nil, notFound(err, "session_not_found", "session not found")
		}
		// A manual model pick on a root session also remembers the pair for
		// future sessions of this project; a child pin never overwrites it.
		if req.Model.Value != "" && !childPinned {
			if updated, wsErr := h.store.SetWorkspaceModel(ctx, session.WorkspaceID, req.Model.Value); wsErr != nil {
				if h.logger != nil {
					h.logger.Warn("daemon: record workspace last model", "workspace", session.WorkspaceID, "error", wsErr)
				}
			} else {
				h.publishWorkspace(protocol.EventWorkspaceUpdated, sessionID, updated.ID,
					&protocol.WorkspaceUpdatedData{Workspace: *toWorkspace(updated)})
			}
		}
	}
	if req.Agent.Set {
		if session, err = h.store.SetSessionAgent(ctx, sessionID, req.Agent.Value); err != nil {
			return nil, notFound(err, "session_not_found", "session not found")
		}
	}
	return toSession(session), nil
}

// DeleteSession implements DELETE /api/v1/sessions/{id}. A session with an
// open execution is refused: the client interrupts it first. Deleting a
// session deletes its subagent subtree; running children are stopped first and
// their reservations released whatever the outcome.
func (h *Handler) DeleteSession(ctx context.Context, params protocol.DeleteSessionParams) error {
	sessionID := string(params.ID)
	var reserved []string
	if h.runtime != nil {
		// Reserve the tree so a wake queued behind this request cannot start
		// an execution between the checks and the delete.
		var ok bool
		reserved, ok = h.runtime.BeginDeleteTree(ctx, sessionID)
		if !ok {
			return apierr.New(http.StatusConflict, apierr.TypeConflict,
				"busy", "session or a subagent has an active execution; interrupt it first")
		}
		defer h.runtime.EndDeleteTree(reserved)
	} else if descendants, err := h.store.DescendantSessionIDs(ctx, sessionID); err == nil {
		reserved = append([]string{sessionID}, descendants...)
	}
	if len(reserved) == 0 {
		reserved = []string{sessionID}
	}
	// Only a delete that passed the busy check drops memory-only state. PTYs
	// are workspace-owned, so they are released rather than killed.
	for _, id := range reserved {
		if h.jobs != nil {
			h.jobs.DeleteSession(id)
		}
		if h.ptys != nil {
			h.ptys.ReleaseSession(id)
		}
	}
	if h.runtime != nil {
		// Evict rebuildable per-session memory caches (snapshotDisabled,
		// snapshot repo cache) while the BeginDeleteTree reservation prevents
		// new executions on these sessions. Compaction locks self-clean at
		// refs==0 and must not be force-deleted.
		h.runtime.CleanupSessionCaches(ctx, reserved)
	}
	if err := h.store.DeleteSession(ctx, sessionID); err != nil {
		return notFound(err, "session_not_found", "session not found")
	}
	return nil
}

// CreatePrompt implements POST /api/v1/sessions/{id}/prompt.
func (h *Handler) CreatePrompt(ctx context.Context, req *protocol.PromptRequest, params protocol.CreatePromptParams) (*protocol.Prompt, error) {
	if h.runtime != nil && !h.runtime.Accepting() {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"shutting_down", "the server is shutting down")
	}
	sessionID := string(params.ID)
	session, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	if session.WorktreeRoot != "" {
		if info, statErr := os.Stat(session.Directory); statErr != nil || !info.IsDir() {
			return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
				"directory_unavailable", "the session's worktree directory has been deleted; this session is read-only")
		}
	}

	delivery := req.Delivery.Or(protocol.InboxDeliveryQueue)
	clientID := string(req.ID.Or(""))
	limit := state.DefaultInboxLimit
	if h.runtime != nil {
		limit = h.runtime.InboxLimit()
	}
	attachmentIDs := make([]string, len(req.Attachments))
	for i, ref := range req.Attachments {
		attachmentIDs[i] = string(ref.AttachmentID)
	}
	text := req.Text.Or("")
	if text == "" && len(attachmentIDs) == 0 {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"empty_prompt", "a prompt needs text or at least one attachment")
	}
	// A prompt that starts with a known command ID is the user invoking that
	// command: the server expands it and admits the expansion at the tail.
	source := state.InboxSource{}
	if expanded, commandID, isCommand, expandErr := h.expandCommandPrompt(ctx, session, clientID, text); expandErr != nil {
		return nil, expandErr
	} else if isCommand {
		text = expanded
		source = state.InboxSource{Type: state.InboxSourceCommand, ID: commandID}
	}
	if h.hooks != nil && h.hooks.Has(hook.DomainSession, hook.HookPrompt, "") {
		alreadyAdmitted := false
		if clientID != "" {
			if existing, getErr := h.store.GetMessage(ctx, clientID); getErr == nil && existing.SessionID == sessionID {
				alreadyAdmitted = true
			}
		}
		if !alreadyAdmitted {
			prepared, prepareErr := h.preparePrompt(ctx, sessionID, clientID, preparedPrompt{
				text: text, delivery: delivery, attachmentIDs: attachmentIDs,
			})
			if prepareErr != nil {
				return nil, prepareErr
			}
			text, delivery, attachmentIDs = prepared.text, prepared.delivery, prepared.attachmentIDs
			if clientID == "" {
				clientID = prepared.messageID
			}
			if text == "" && len(attachmentIDs) == 0 {
				return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
					"empty_prompt", "a prompt needs text or at least one attachment")
			}
		}
	}
	// ZCode heldQueueInputRequiresChoice: while a queue paused by a user stop
	// (`stopped` reason, ZCode completedInterrupted) still holds pending queue
	// items and the session is idle, interactive UI resolves the held queue
	// via an explicit disposition. Requests without a disposition (or an
	// error-paused queue) keep ordinary admission semantics — the item joins
	// the queue and stays paused — so admission never wedges or surprises a
	// non-interactive caller into jumping the queue.
	runItemNow := false
	if delivery == protocol.InboxDeliveryQueue {
		if sessNow, getErr := h.store.GetSession(ctx, sessionID); getErr == nil && sessNow.InboxPaused {
			if items, listErr := h.store.ListPendingItems(ctx, sessionID); listErr == nil {
				currentIDs := pendingHeldQueueIDs(items)
				if len(currentIDs) == 0 {
					// An empty queue has nothing left to protect: clear a
					// leftover pause (e.g. last item withdrawn) before
					// admitting so the new prompt never wedges invisibly.
					if resumeErr := h.store.ResumeInbox(ctx, sessionID); resumeErr != nil {
						return nil, resumeErr
					}
				} else if string(sessNow.InboxPauseReason) == string(protocol.InboxPauseStopped) {
					running := h.runtime != nil && h.runtime.Active(sessionID)
					if exec, execErr := h.store.LatestExecution(ctx, sessionID); execErr == nil &&
						exec.Status == protocol.ExecutionStatusRunning {
						running = true
					}
					if !running {
						disp, _ := req.HeldQueueDisposition.Get()
						if disp != "" {
							if req.ExpectedHeldQueueItemIds != nil && !sameHeldQueueSet(currentIDs, req.ExpectedHeldQueueItemIds) {
								return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
									"held_queue_changed", "the queue changed; confirm again")
							}
							if disp == protocol.HeldQueueDispositionClearQueueAndSend {
								removed, clearErr := h.store.ClearPendingQueueItemsAndResume(ctx, sessionID)
								if clearErr != nil {
									return nil, clearErr
								}
								if h.inboxLocks != nil {
									for _, id := range removed {
										h.inboxLocks.Release(sessionID, id)
									}
								}
							} else {
								runItemNow = true
							}
						}
					}
				}
			}
		}
	}

	message, item, err := h.store.AdmitPrompt(ctx, sessionID, state.Prompt{
		ClientID:      clientID,
		Text:          text,
		Delivery:      delivery,
		AttachmentIDs: attachmentIDs,
		Source:        source,
	}, limit)
	switch {
	case err == nil:
		if clientID != "" && h.hooks != nil {
			h.promptHookMu.Lock()
			delete(h.promptHookCache, sessionID+"\x00"+clientID)
			h.promptHookMu.Unlock()
		}
	case errors.Is(err, state.ErrIDConflict):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"id_conflict", "the supplied ID already names a different item")
	case errors.Is(err, state.ErrInboxFull):
		return nil, apierr.New(http.StatusTooManyRequests, apierr.TypeTooManyRequests,
			"inbox_full", "the session inbox is full")
	case errors.Is(err, state.ErrTooManyAttachments):
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"too_many_attachments", "a message may carry at most 8 attachments")
	case errors.Is(err, state.ErrMessageAttachmentsTooLarge):
		return nil, apierr.New(http.StatusRequestEntityTooLarge, apierr.TypePayloadTooLarge,
			"payload_too_large", "a message may carry at most 40 MiB of attachments")
	case errors.Is(err, state.ErrInvalidAttachment):
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_attachment", "an attachment is missing or belongs to another session")
	case errors.Is(err, state.ErrNotFound):
		return nil, notFound(err, "session_not_found", "session not found")
	default:
		return nil, err
	}

	if h.runtime != nil {
		if runItemNow {
			h.runtime.WakeItem(ctx, sessionID, session.WorkspaceID, item.ID)
		} else {
			h.runtime.Wake(ctx, sessionID, session.WorkspaceID)
		}
	}
	return &protocol.Prompt{Message: *toMessage(message, nil), Inbox: *toInboxItem(item, "")}, nil
}

// pendingHeldQueueIDs returns the IDs of pending queue-delivery items in order.
func pendingHeldQueueIDs(items []state.InboxItem) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		if item.Delivery == protocol.InboxDeliveryQueue {
			ids = append(ids, item.ID)
		}
	}
	return ids
}

// sameHeldQueueSet reports that expected names exactly the current pending
// queue IDs (duplicates in expected are rejected like ZCode's sameItems check).
func sameHeldQueueSet(current []string, expected []protocol.ID) bool {
	if len(current) != len(expected) {
		return false
	}
	set := make(map[string]struct{}, len(current))
	for _, id := range current {
		set[id] = struct{}{}
	}
	seen := make(map[string]struct{}, len(expected))
	for _, id := range expected {
		s := string(id)
		if _, ok := set[s]; !ok {
			return false
		}
		if _, dup := seen[s]; dup {
			return false
		}
		seen[s] = struct{}{}
	}
	return true
}

// hookDelivery maps the protocol delivery to the hook schema's union.
func hookDelivery(delivery protocol.InboxDelivery) hook.Delivery {
	if delivery == protocol.InboxDeliverySteer {
		return hook.DeliverySteer
	}
	return hook.DeliveryQueue
}

// preparedPrompt is one prompt after its session.prompt hook ran. The retry
// cache keeps failed or in-flight admissions' prepared value so a repeated
// client message ID never reruns the hook.
type preparedPrompt struct {
	messageID     string
	text          string
	delivery      protocol.InboxDelivery
	attachmentIDs []string
}

type promptHookOutcome struct {
	prepared preparedPrompt
	err      error
}

// preparePrompt runs the prompt hook once per client message ID. A supplied
// ID shares one prepared outcome across retries and concurrent submissions;
// an admission that already exists skips the hook entirely. PromptInput.Files
// round-trips the prompt's stored attachments as attachment:// URIs;
// Agents, Skills, and event.Metadata stay schema-only because Artemis has no
// prompt-level storage for them.
func (h *Handler) preparePrompt(ctx context.Context, sessionID, clientID string, current preparedPrompt) (preparedPrompt, error) {
	messageID := clientID
	generated := false
	if messageID == "" {
		messageID = protocol.NewID(protocol.PrefixMessage)
		generated = true
	}
	current.messageID = messageID
	if generated {
		return h.triggerPromptHook(ctx, sessionID, current)
	}
	key := sessionID + "\x00" + clientID
	h.promptHookMu.Lock()
	defer h.promptHookMu.Unlock()
	if cached, ok := h.promptHookCache[key]; ok {
		return cached.prepared, cached.err
	}
	if existing, err := h.store.GetMessage(ctx, clientID); err == nil && existing.SessionID == sessionID {
		return current, nil
	}
	prepared, err := h.triggerPromptHook(ctx, sessionID, current)
	if h.promptHookCache == nil || len(h.promptHookCache) >= 1024 {
		h.promptHookCache = map[string]promptHookOutcome{}
	}
	h.promptHookCache[key] = promptHookOutcome{prepared: prepared, err: err}
	return prepared, err
}

func (h *Handler) triggerPromptHook(ctx context.Context, sessionID string, current preparedPrompt) (preparedPrompt, error) {
	var files []hook.PromptInputFileAttachment
	if len(current.attachmentIDs) > 0 {
		files = make([]hook.PromptInputFileAttachment, 0, len(current.attachmentIDs))
		for _, id := range current.attachmentIDs {
			file := hook.PromptInputFileAttachment{URI: "attachment://" + id}
			if attachment, err := h.store.GetAttachment(ctx, id); err == nil && attachment != nil {
				file.Name = attachment.Filename
			}
			files = append(files, file)
		}
	}
	event := &hook.SessionPrompt{
		SessionID: sessionID,
		MessageID: current.messageID,
		Prompt:    hook.PromptInput{Text: current.text, Files: files},
		Delivery:  hookDelivery(current.delivery),
	}
	h.hooks.TriggerSessionPrompt(event)
	prepared := preparedPrompt{
		messageID: current.messageID,
		text:      event.Prompt.Text,
		delivery:  current.delivery,
	}
	switch event.Delivery {
	case hook.DeliverySteer:
		prepared.delivery = protocol.InboxDeliverySteer
	case hook.DeliveryQueue:
		prepared.delivery = protocol.InboxDeliveryQueue
	}
	if event.Prompt.Files != nil {
		ids, err := hookPromptAttachmentIDs(event.Prompt.Files)
		if err != nil {
			return preparedPrompt{}, err
		}
		prepared.attachmentIDs = ids
	}
	return prepared, nil
}

func hookPromptAttachmentIDs(files []hook.PromptInputFileAttachment) ([]string, error) {
	ids := make([]string, 0, len(files))
	for _, file := range files {
		if !strings.HasPrefix(file.URI, "attachment://") {
			return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
				"invalid_attachment", "a prompt hook file must use an attachment:// URI")
		}
		id := strings.TrimPrefix(file.URI, "attachment://")
		if id == "" {
			return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
				"invalid_attachment", "a prompt hook file must name a stored attachment")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// CompactSession implements POST /api/v1/sessions/{id}/compact. Generation is
// blocking; the reply carries the stored record, which the sync read and the
// durable log also expose.
func (h *Handler) CompactSession(ctx context.Context, params protocol.CompactSessionParams) (*protocol.Compaction, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	if h.runtime == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"compaction_unavailable", "compaction is not available in this build")
	}
	if !h.runtime.Accepting() {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"shutting_down", "the server is shutting down")
	}
	record, err := h.runtime.CompactSession(ctx, sessionID)
	switch {
	case err == nil:
	case errors.Is(err, agent.ErrSessionBusy):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"busy", "session is busy; wait for the current execution or compaction to finish")
	case errors.Is(err, agent.ErrNothingToCompact):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"nothing_to_compact", "there is no earlier exchange to replace")
	case errors.Is(err, agent.ErrSummaryIncomplete):
		return nil, apierr.New(http.StatusBadGateway, apierr.TypeUnavailable,
			"compaction_failed", "the summary did not match the required summary template")
	case errors.Is(err, state.ErrNotFound):
		return nil, notFound(err, "session_not_found", "session not found")
	default:
		h.logger.ErrorContext(ctx, "daemon: compact session", "session", sessionID, "error", err)
		return nil, apierr.New(http.StatusBadGateway, apierr.TypeUnavailable,
			"compaction_failed", "the summary could not be generated")
	}
	return toCompaction(record), nil
}

// GenerateSession implements POST /api/v1/sessions/{id}/generate. It runs one
// transient text generation against the session's current context without
// admitting inbox items or writing durable messages or execution events.
func (h *Handler) GenerateSession(ctx context.Context, req *protocol.GenerateRequest, params protocol.GenerateSessionParams) (*protocol.GenerateResponse, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	if h.runtime == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"generate_unavailable", "text generation is not available in this build")
	}
	if !h.runtime.Accepting() {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"shutting_down", "the server is shutting down")
	}
	result, err := h.runtime.GenerateSession(ctx, sessionID, req.Prompt)
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return nil, notFound(err, "session_not_found", "session not found")
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var providerErr *provider.Error
		if errors.As(err, &providerErr) {
			message := providerErr.Message
			if message == "" {
				message = "the generation request failed"
			}
			if providerErr.Code == provider.CodeRateLimited {
				return nil, apierr.New(http.StatusTooManyRequests, apierr.TypeTooManyRequests,
					providerErr.Code, message)
			}
			code := providerErr.Code
			if code == "" {
				code = "generate_failed"
			}
			return nil, apierr.New(http.StatusBadGateway, apierr.TypeUnavailable, code, message)
		}
		h.logger.ErrorContext(ctx, "daemon: generate session text", "session", sessionID, "error", err)
		return nil, apierr.New(http.StatusBadGateway, apierr.TypeUnavailable,
			"generate_failed", "the generation request failed")
	}
	out := &protocol.GenerateResponse{Text: result.Text}
	if result.Usage != nil {
		out.Usage = protocol.NewOptUsage(toWireUsage(result.Usage))
	}
	return out, nil
}

// InterruptSession implements POST /api/v1/sessions/{id}/interrupt. It
// acknowledges with 202 whether or not an execution is running, whether the
// request stopped work or was a targeted no-op (P2-3, ADR-0039).
func (h *Handler) InterruptSession(ctx context.Context, req protocol.OptInterruptRequest, params protocol.InterruptSessionParams) error {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return notFound(err, "session_not_found", "session not found")
	}
	if req.Set {
		// Targeted generation stop. Mismatch or idle is a 202 no-op that must
		// not cancel executions, background jobs, claims or inbox state.
		if h.runtime == nil {
			return nil
		}
		applied, descendants := h.runtime.InterruptExpected(sessionID, req.Value.ExpectedExecutionId)
		if applied && h.jobs != nil {
			h.jobs.CancelSession(sessionID)
			for _, id := range descendants {
				if id != sessionID {
					h.jobs.CancelSession(id)
				}
			}
		}
		return nil
	}

	// Legacy bodyless request (or empty JSON body): session-wide stop.
	var descendants []string
	if h.runtime != nil {
		// InterruptTree resolves the descendant IDs once and returns them so
		// jobs cancellation below reuses that walk instead of issuing a second
		// DescendantSessionIDs query (P2-1, ADR-0038).
		descendants, _ = h.runtime.InterruptTree(sessionID)
	} else if h.jobs != nil {
		if children, err := h.store.DescendantSessionIDs(ctx, sessionID); err == nil {
			descendants = children
		}
	}
	// An interrupt is a session-wide stop: its background jobs, and those of
	// its subagent tree, go with it.
	if h.jobs != nil {
		h.jobs.CancelSession(sessionID)
		for _, id := range descendants {
			h.jobs.CancelSession(id)
		}
	}
	return nil
}

// GetSessionSync implements GET /api/v1/sessions/{id}/sync.
func (h *Handler) GetSessionSync(ctx context.Context, params protocol.GetSessionSyncParams) (*protocol.SessionSync, error) {
	sessionID := string(params.ID)
	current, err := h.store.SessionState(ctx, sessionID)
	if err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	// The log is the only place a tool call's input and result live; the
	// read replays it so the message carries its calls with their states.
	exchanges, err := h.store.ToolExchanges(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	calls := toolCallsByMessage(exchanges)

	sync := &protocol.SessionSync{
		Session:         *toSession(current.Session),
		Watermark:       current.Watermark,
		Messages:        make([]protocol.Message, 0, len(current.Messages)),
		Inbox:           make([]protocol.InboxItem, len(current.Inbox)),
		Todos:           make([]protocol.TodoItem, len(current.Todos)),
		Compactions:     make([]protocol.Compaction, len(current.Compactions)),
		Questions:       []protocol.Question{},
		WorktreeMarkers: make([]protocol.WorktreeMarker, 0, len(current.WorktreeMarkers)),
	}
	for i := range current.WorktreeMarkers {
		sync.WorktreeMarkers = append(sync.WorktreeMarkers, toWorktreeMarker(&current.WorktreeMarkers[i]))
	}
	for i := range current.Messages {
		if current.Messages[i].Notice == protocol.MessageNoticeInterrupt {
			// Model-only interrupt marker: never part of visible client messages.
			continue
		}
		sync.Messages = append(sync.Messages, *toMessage(&current.Messages[i], calls[current.Messages[i].ID]))
	}
	for i := range current.Inbox {
		editor := ""
		if h.inboxLocks != nil {
			editor = h.inboxLocks.Held(sessionID, current.Inbox[i].ID)
		}
		sync.Inbox[i] = *toInboxItem(&current.Inbox[i], editor)
	}
	for i, item := range current.Todos {
		sync.Todos[i] = toTodo(item)
	}
	if h.jobs != nil {
		for _, snapshot := range h.jobs.List(sessionID) {
			sync.Jobs = append(sync.Jobs, toJobSummary(snapshot))
		}
	}
	subagents, err := h.store.SubagentActivity(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	sync.Subagents = make([]protocol.SubagentActivity, 0, len(subagents))
	for _, item := range subagents {
		entry := protocol.SubagentActivity{
			ChildSessionID: protocol.ID(item.ChildSessionID),
			Title:          item.Title,
			Status:         protocol.SubagentActivityStatus(item.Status),
			StartedAt:      item.StartedMs,
		}
		if item.EndedMs > 0 {
			entry.EndedAt = protocol.NewOptInt64(item.EndedMs)
		}
		sync.Subagents = append(sync.Subagents, entry)
	}
	for i := range current.Compactions {
		sync.Compactions[i] = *toCompaction(&current.Compactions[i])
	}
	if h.questions != nil {
		for _, pending := range h.questions.Pending(sessionID) {
			sync.Questions = append(sync.Questions, toQuestion(pending))
		}
	}
	if current.Execution != nil {
		sync.Execution = protocol.NewOptExecutionState(*toExecutionState(current.Execution))
	}
	if h.runtime != nil {
		if messageID, text, ok := h.runtime.Streaming(sessionID); ok {
			active := protocol.ActiveMessage{
				MessageID: protocol.ID(messageID),
				Text:      text,
			}
			if _, reasoning, ok := h.runtime.StreamingReasoning(sessionID); ok {
				active.Reasoning = protocol.NewOptString(reasoning)
			}
			sync.Streaming = protocol.NewOptActiveMessage(active)
		}
	}
	timings, err := turnTimingsFromLog(ctx, h.store, sessionID, current.Watermark)
	if err != nil {
		return nil, err
	}
	sync.TurnTimings = timings
	return sync, nil
}

// turnTimingsFromLog replays the durable delivery and execution boundary events
// up to the sync watermark into per-turn timing facts. Because the read is
// bounded by `upto`, an event appended after the snapshot's watermark arrives
// over SSE instead and is never counted twice.
func turnTimingsFromLog(ctx context.Context, store *state.Store, sessionID string, upto int64) ([]protocol.TurnTiming, error) {
	book := protocol.NewTurnTimingBook()
	var after int64
	for after < upto {
		page, err := store.ReadEvents(ctx, sessionID, after, upto, 1000)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
		for _, event := range page {
			after = event.Seq
			if !protocol.IsTurnTimingEvent(event.Type) {
				continue
			}
			data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
			if err != nil {
				return nil, fmt.Errorf("decode %s for turn timings: %w", event.Type, err)
			}
			book.Apply(event.CreatedMs, data)
		}
	}
	return book.List(), nil
}

// MarkSessionRead implements POST /api/v1/sessions/{id}/read. Unread is
// organizational state, so the clear appends no event: every client learns it
// through the transient session.unread.changed broadcast.
func (h *Handler) MarkSessionRead(ctx context.Context, req *protocol.SessionReadRequest, params protocol.MarkSessionReadParams) (*protocol.Session, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	expected := req.ExpectedUnreadAt.Or(0)
	cleared, err := h.store.MarkSessionRead(ctx, sessionID, expected)
	if err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	// The reply reports the marker as the server stores it now: a
	// compare-and-clear that lost its race returns the newer marker it kept,
	// never the stale snapshot the request opened with.
	session, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	if cleared {
		h.publishSessionUnread(session)
	}
	return toSession(session), nil
}

// MarkSessionUnread implements POST /api/v1/sessions/{id}/unread. The marker
// never moves backward, so two clients racing the same completion converge on
// one marker.
func (h *Handler) MarkSessionUnread(ctx context.Context, req *protocol.SessionUnreadRequest, params protocol.MarkSessionUnreadParams) (*protocol.Session, error) {
	sessionID := string(params.ID)
	session, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	at := req.At.Or(0)
	marker, err := h.store.MarkSessionUnread(ctx, sessionID, at)
	if err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	session.UnreadAt = marker
	h.publishSessionUnread(session)
	return toSession(session), nil
}

// publishSessionUnread broadcasts one session's unread marker on the volatile
// global feed. Zero means the session was read.
func (h *Handler) publishSessionUnread(session *state.Session) {
	if h.publish == nil {
		return
	}
	h.publish(protocol.EventSessionUnreadChanged, session.ID, session.WorkspaceID,
		&protocol.SessionUnreadChangedData{UnreadAt: session.UnreadAt})
}

func toSession(s *state.Session) *protocol.Session {
	out := &protocol.Session{
		ID:          protocol.ID(s.ID),
		WorkspaceID: protocol.ID(s.WorkspaceID),
		Directory:   s.Directory,
		Title:       s.Title,
		Status:      protocol.SessionStatus(s.Status),
		Depth:       protocol.NewOptInt64(s.Depth),
		InboxPaused: protocol.NewOptBool(s.InboxPaused),
		Created:     s.CreatedMs,
		Updated:     s.UpdatedMs,
	}
	if s.UnreadAt > 0 {
		out.UnreadAt = protocol.NewOptInt64(s.UnreadAt)
	}
	if s.WorktreeRoot != "" {
		out.WorktreeRoot = protocol.NewOptString(s.WorktreeRoot)
		if info, statErr := os.Stat(s.Directory); statErr != nil || !info.IsDir() {
			out.DirectoryAvailable = protocol.NewOptBool(false)
		}
	}
	if s.ParentID != "" {
		out.ParentID = protocol.NewOptID(protocol.ID(s.ParentID))
	}
	if s.AgentID != "" {
		out.AgentID = protocol.NewOptString(s.AgentID)
	}
	if s.Model != "" {
		out.Model = protocol.NewOptString(s.Model)
	}
	if s.InboxPaused && s.InboxPauseReason != "" {
		out.InboxPauseReason = protocol.NewOptSessionInboxPauseReason(
			protocol.SessionInboxPauseReason(s.InboxPauseReason))
	}
	return out
}

func toMessage(m *state.Message, calls []protocol.ToolCall) *protocol.Message {
	message := &protocol.Message{
		ID:          protocol.ID(m.ID),
		Role:        m.Role,
		Text:        m.Text,
		Status:      m.Status,
		Attachments: toMessageAttachments(m.Attachments),
		Created:     m.CreatedMs,
	}
	if m.Source != "" {
		message.Source = protocol.NewOptString(m.Source)
	}
	if m.Notice != "" {
		message.Notice = protocol.NewOptString(m.Notice)
	}
	if m.Description != "" {
		message.Description = protocol.NewOptString(m.Description)
	}
	if len(m.Metadata) > 0 {
		var metadata protocol.MessageMetadata
		if err := json.Unmarshal(m.Metadata, &metadata); err == nil && metadata != nil {
			message.Metadata = protocol.NewOptMessageMetadata(metadata)
		}
	}
	if len(m.Reasoning) > 0 {
		// Display data only: the provider-owned replay artifacts stay
		// durable server-side and never reach the wire.
		reasoning := make([]protocol.MessageReasoning, 0, len(m.Reasoning))
		for _, part := range m.Reasoning {
			if part.Text == "" {
				continue
			}
			reasoning = append(reasoning, protocol.MessageReasoning{
				Text:       part.Text,
				DurationMs: protocol.NewOptInt64(part.DurationMs),
			})
		}
		if len(reasoning) > 0 {
			message.Reasoning = reasoning
		}
	}
	if len(calls) > 0 {
		message.ToolCalls = calls
	}
	if m.Step != 0 {
		message.Step = protocol.NewOptInt64(m.Step)
	}
	if m.Usage != nil {
		usage := protocol.Usage{
			InputTokens:      m.Usage.InputTokens,
			OutputTokens:     m.Usage.OutputTokens,
			ReasoningTokens:  m.Usage.ReasoningTokens,
			CacheReadTokens:  m.Usage.CacheReadTokens,
			CacheWriteTokens: m.Usage.CacheWriteTokens,
		}
		usage.TotalTokens = protocol.NewOptInt64(m.Usage.TotalTokens)
		usage.NonCachedInputTokens = protocol.NewOptInt64(m.Usage.NonCachedInputTokens)
		if m.Usage.CostUSD != nil {
			usage.CostUSD = protocol.NewOptString(*m.Usage.CostUSD)
		}
		if m.Usage.Source != "" {
			usage.Source = protocol.NewOptUsageSource(protocol.UsageSource(m.Usage.Source))
		}
		if m.Usage.ProviderID != "" {
			usage.ProviderID = protocol.NewOptString(m.Usage.ProviderID)
		}
		if m.Usage.ModelID != "" {
			usage.ModelID = protocol.NewOptString(m.Usage.ModelID)
		}
		if m.Usage.Variant != "" {
			usage.Variant = protocol.NewOptString(m.Usage.Variant)
		}
		message.Usage = protocol.NewOptUsage(usage)
	}
	return message
}

// toolCallsByMessage groups the session's tool calls by the assistant
// message that emitted them, in call order, as the wire's read model. A
// call without a terminal fact reads as running.
func toolCallsByMessage(exchanges []state.ToolExchange) map[string][]protocol.ToolCall {
	if len(exchanges) == 0 {
		return nil
	}
	out := make(map[string][]protocol.ToolCall, len(exchanges))
	for _, exchange := range exchanges {
		call := protocol.ToolCall{
			ToolCallID: exchange.ToolCallID,
			Tool:       exchange.Tool,
			Status:     wireToolCallStatus(exchange),
		}
		if exchange.Title != "" {
			call.Title = protocol.NewOptString(exchange.Title)
		}
		if len(exchange.Input) > 0 {
			var input protocol.ToolCallInput
			if err := json.Unmarshal(exchange.Input, &input); err == nil && input != nil {
				call.Input = protocol.NewOptToolCallInput(input)
			}
		}
		call.Content = protocol.ToolContentFrom(exchange.Content)
		if len(exchange.Metadata) > 0 {
			var metadata protocol.ToolCallMetadata
			if err := json.Unmarshal(exchange.Metadata, &metadata); err == nil && metadata != nil {
				call.Metadata = protocol.NewOptToolCallMetadata(metadata)
			}
		}
		if exchange.Error != nil {
			call.Error = protocol.NewOptToolCallError(protocol.ToolCallError{
				Type: exchange.Error.Type, Message: exchange.Error.Message,
			})
		}
		if exchange.DurationMs > 0 {
			call.DurationMs = protocol.NewOptInt64(exchange.DurationMs)
		}
		out[exchange.MessageID] = append(out[exchange.MessageID], call)
	}
	return out
}

// wireToolCallStatus maps the log's terminal fact to the wire's status; an
// open call reads as running, and cancelled/user-stopped calls read as stopped.
func wireToolCallStatus(exchange state.ToolExchange) protocol.ToolCallStatus {
	switch exchange.Status {
	case "completed":
		return protocol.ToolCallStatusSuccess
	case "error":
		if exchange.Error != nil && protocol.ToolStoppedByCancel(exchange.Error.Type, exchange.Error.Metadata) {
			return protocol.ToolCallStatusStopped
		}
		return protocol.ToolCallStatusFailed
	}
	return protocol.ToolCallStatusRunning
}

func toInboxItem(item *state.InboxItem, editor string) *protocol.InboxItem {
	out := &protocol.InboxItem{
		ID:        protocol.ID(item.ID),
		MessageID: protocol.ID(item.MessageID),
		Delivery:  item.Delivery,
		State:     item.State,
		Created:   item.CreatedMs,
	}
	if editor != "" && item.State == protocol.InboxStatePending {
		out.EditLock = protocol.NewOptInboxItemEditLock(protocol.InboxItemEditLock{Editor: editor})
	}
	if item.SourceType != "" {
		source := protocol.InboxSource{Type: item.SourceType}
		switch item.SourceType {
		case "job":
			if item.SourceID != "" {
				source.JobID = protocol.NewOptID(protocol.ID(item.SourceID))
			}
		case "subagent":
			if item.SourceID != "" {
				source.SubagentID = protocol.NewOptID(protocol.ID(item.SourceID))
			}
		case state.InboxSourceCommand:
			if item.SourceID != "" {
				source.CommandID = protocol.NewOptString(item.SourceID)
			}
		}
		out.Source = protocol.NewOptInboxSource(source)
	}
	return out
}

// toTodo converts one projected todo item to the wire shape.
func toTodo(item todo.Item) protocol.TodoItem {
	return protocol.TodoItem{
		ID:      protocol.ID(item.ID),
		Content: item.Content,
		Status:  protocol.TodoStatus(item.Status),
	}
}

// toCompaction converts one projected compaction record to the wire shape.
func toCompaction(record *state.Compaction) *protocol.Compaction {
	status := record.Status
	if status == "" {
		status = protocol.CompactionStatusCompleted
	}
	out := &protocol.Compaction{
		ID:                         protocol.ID(record.ID),
		Agent:                      record.Agent,
		Trigger:                    protocol.CompactionTrigger(record.Trigger),
		Status:                     protocol.NewOptCompactionStatus(status),
		Summary:                    record.Summary,
		FirstKeptMessageID:         record.FirstKeptMessageID,
		SummarizedThroughMessageID: record.SummarizedThroughMessageID,
		BeforeTokens:               record.BeforeTokens,
		AfterTokens:                record.AfterTokens,
		Created:                    record.CreatedMs,
	}
	if record.Recent != "" {
		out.Recent = protocol.NewOptString(record.Recent)
	}
	if record.Model != "" {
		out.Model = protocol.NewOptString(record.Model)
	}
	if record.InputID != "" {
		out.InputID = protocol.NewOptString(record.InputID)
	}
	if record.ErrorCode != "" {
		out.ErrorCode = protocol.NewOptString(record.ErrorCode)
	}
	if record.ErrorMessage != "" {
		out.ErrorMessage = protocol.NewOptString(record.ErrorMessage)
	}
	if record.Usage != nil {
		out.Usage = protocol.NewOptUsage(toWireUsage(record.Usage))
	}
	return out
}

func toWireUsage(usage *protocol.UsageData) protocol.Usage {
	if usage == nil {
		return protocol.Usage{}
	}
	out := protocol.Usage{
		InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens,
		ReasoningTokens: usage.ReasoningTokens, CacheReadTokens: usage.CacheReadTokens,
		CacheWriteTokens: usage.CacheWriteTokens,
	}
	if usage.TotalTokens != 0 {
		out.TotalTokens = protocol.NewOptInt64(usage.TotalTokens)
	}
	if usage.NonCachedInputTokens != 0 {
		out.NonCachedInputTokens = protocol.NewOptInt64(usage.NonCachedInputTokens)
	}
	if usage.CostUSD != nil {
		out.CostUSD = protocol.NewOptString(*usage.CostUSD)
	}
	if usage.Source != "" {
		out.Source = protocol.NewOptUsageSource(protocol.UsageSource(usage.Source))
	}
	if usage.ProviderID != "" {
		out.ProviderID = protocol.NewOptString(usage.ProviderID)
	}
	if usage.ModelID != "" {
		out.ModelID = protocol.NewOptString(usage.ModelID)
	}
	if usage.Variant != "" {
		out.Variant = protocol.NewOptString(usage.Variant)
	}
	return out
}

func toExecutionState(execution *state.Execution) *protocol.ExecutionState {
	out := &protocol.ExecutionState{
		ID:      protocol.ID(execution.ID),
		Status:  execution.Status,
		Started: execution.StartedMs,
	}
	if execution.Reason != "" {
		out.Reason = protocol.NewOptInterruptReason(execution.Reason)
	}
	if execution.Code != "" {
		out.Code = protocol.NewOptString(execution.Code)
	}
	if execution.Message != "" {
		out.Message = protocol.NewOptString(execution.Message)
	}
	if execution.EndedMs != 0 {
		out.Ended = protocol.NewOptInt64(execution.EndedMs)
	}
	return out
}
