package clientcore

import (
	"context"
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// ReplyOutcome is how one permission or question reply settled.
type ReplyOutcome string

const (
	// ReplyApplied reports that this client's reply won and the ask is
	// resolved.
	ReplyApplied ReplyOutcome = "applied"
	// ReplyAlreadyAnswered reports that another client's reply won. The ask
	// is dismissed; the result carries the winner for the notice.
	ReplyAlreadyAnswered ReplyOutcome = "already_answered"
	// ReplyAlwaysUnavailable reports that the server refused Always for this
	// ask. The request stays pending and its Always option is disabled.
	ReplyAlwaysUnavailable ReplyOutcome = "always_unavailable"
	// ReplyGone reports that the ask is no longer pending server-side. It
	// is removed.
	ReplyGone ReplyOutcome = "gone"
	// ReplyPolicyDenied reports that the server resolved the ask as a
	// policy denial: the tool call fails, so the ask is removed and the
	// caller learns the tool will fail.
	ReplyPolicyDenied ReplyOutcome = "policy_denied"
)

// Winner is the reply that beat this client's to an ask.
type Winner struct {
	Decision string
	Actor    string
	At       int64
	Message  string
}

// ReplyResult reports one reply's settlement.
type ReplyResult struct {
	Outcome ReplyOutcome
	// Winner is set for ReplyAlreadyAnswered.
	Winner *Winner
	// Resources names what Always could not cover, for
	// ReplyAlwaysUnavailable.
	Resources []string
	// SavedRules lists the rules an applied Always reply created.
	SavedRules []protocol.ID
	// Err carries a failure that left the ask pending: a transport error, a
	// validation error, or an unexpected server reply. The double-submit
	// lock releases on any settlement, so a transient failure can retry.
	Err error
}

// PromptResult reports one prompt send's settlement.
type PromptResult struct {
	// ClientID is the idempotent inbox ID the send used. A retry reuses it,
	// never mints a second one.
	ClientID protocol.ID
	// Message and Inbox are the authoritative message and inbox item, set
	// when the send succeeded.
	Message *protocol.Message
	Inbox   *protocol.InboxItem
	Err     error
}

// PromptInput is one prompt to admit.
type PromptInput struct {
	// ID is the idempotent inbox ID to reuse across retries. Empty mints a
	// fresh one.
	ID protocol.ID
	// Text is the prompt text. It may be empty only when attachments
	// travel with it.
	Text string
	// Delivery is steer or queue. Zero means queue.
	Delivery protocol.InboxDelivery
	// Attachments are the attachment references, in part order.
	Attachments []protocol.AttachmentRef
	// HeldQueueDisposition resolves a held queue (`choice` routing) after
	// user confirmation; empty lets the server apply its keep-and-send default.
	HeldQueueDisposition protocol.HeldQueueDisposition
	// ExpectedHeldQueueItemIDs pins the queue items frozen in the confirmation
	// dialog; nil leaves the set unpinned, non-nil is sent as given.
	ExpectedHeldQueueItemIDs []protocol.ID
}

// SendPrompt admits a prompt through the optimistic overlay: the pending
// message and inbox item appear at once, the POST carries the idempotent
// inbox ID so a retry cannot admit a second prompt, and whichever of the
// reply and the durable event lands first reconciles the overlay exactly
// once. The returned channel carries exactly one result.
//
// The in-flight check happens on the caller's goroutine, so a second send
// with the same inbox ID is refused before it can queue behind the first.
// A send to a session with no projection still posts, but shows nothing
// optimistic: the session is not being displayed yet.
func (s *ServerCore) SendPrompt(ctx context.Context, session protocol.ID, in PromptInput) <-chan PromptResult {
	result := make(chan PromptResult, 1)
	if in.ID == "" {
		in.ID = protocol.ID(protocol.NewID(protocol.PrefixMessage))
	}
	s.mu.Lock()
	if _, flying := s.promptFlight[in.ID]; flying {
		s.mu.Unlock()
		result <- PromptResult{ClientID: in.ID, Err: ErrPromptInFlight}
		return result
	}
	s.promptFlight[in.ID] = struct{}{}
	_, hasProjection := s.sessions[session]
	s.mu.Unlock()
	if !hasProjection {
		// No projection to overlay: post through the owner without the
		// optimistic insert, so the command still serializes with the
		// deliveries.
		accepted := s.enqueue(func() {
			_, err := s.conn.SendPrompt(ctx, session, &protocol.PromptRequest{
				ID:                       protocol.NewOptID(in.ID),
				Text:                     protocol.NewOptString(in.Text),
				Delivery:                 deliveryOrQueue(in.Delivery),
				Attachments:              in.Attachments,
				HeldQueueDisposition:     optHeldQueueDisposition(in.HeldQueueDisposition),
				ExpectedHeldQueueItemIds: copyNonNilIDs(in.ExpectedHeldQueueItemIDs),
			})
			s.mu.Lock()
			delete(s.promptFlight, in.ID)
			s.mu.Unlock()
			result <- PromptResult{ClientID: in.ID, Err: err}
		})
		if !accepted {
			s.mu.Lock()
			delete(s.promptFlight, in.ID)
			s.mu.Unlock()
			result <- PromptResult{ClientID: in.ID, Err: ErrUnknownServer}
		}
		return result
	}
	if !s.enqueue(func() {
		s.runSendPrompt(ctx, session, in, result)
	}) {
		s.rollbackPrompt(session, in.ID)
		s.mu.Lock()
		delete(s.promptFlight, in.ID)
		s.mu.Unlock()
		result <- PromptResult{ClientID: in.ID, Err: ErrUnknownServer}
	}
	return result
}

// deliveryOrQueue maps an empty delivery to the documented queue default.
func deliveryOrQueue(delivery protocol.InboxDelivery) protocol.OptInboxDelivery {
	if delivery == "" {
		delivery = protocol.InboxDeliveryQueue
	}
	return protocol.NewOptInboxDelivery(delivery)
}

func optHeldQueueDisposition(d protocol.HeldQueueDisposition) protocol.OptHeldQueueDisposition {
	if d == "" {
		return protocol.OptHeldQueueDisposition{}
	}
	return protocol.NewOptHeldQueueDisposition(d)
}

func copyNonNilIDs(ids []protocol.ID) []protocol.ID {
	if ids == nil {
		return nil
	}
	return append([]protocol.ID{}, ids...)
}

// runSendPrompt applies the optimistic overlay, posts, and reconciles.
func (s *ServerCore) runSendPrompt(ctx context.Context, session protocol.ID, in PromptInput, result chan<- PromptResult) {
	now := s.core.timeNowUnixMilli()
	s.mu.Lock()
	state := s.sessionStateLocked(session)
	message := protocol.Message{
		ID:      in.ID,
		Role:    protocol.MessageRoleUser,
		Text:    in.Text,
		Status:  protocol.MessageStatusComplete,
		Created: now,
	}
	item := protocol.InboxItem{
		ID:        in.ID,
		MessageID: in.ID,
		Delivery:  in.Delivery,
		State:     protocol.InboxStatePending,
		Created:   now,
	}
	if item.Delivery == "" {
		item.Delivery = protocol.InboxDeliveryQueue
	}
	state.projection.upsertMessage(message)
	state.projection.upsertInbox(item)
	// The queue panel renders the pending item at once, from the text it
	// carries.
	if item.Delivery == protocol.InboxDeliveryQueue {
		state.projection.stashPreview(item.ID, message.Text, message.Attachments)
	}
	state.projection.markPendingMessage(in.ID)
	state.projection.markPendingInbox(in.ID)
	trimMessagesLocked(&state.projection, s.core.limits)
	s.mu.Unlock()
	s.core.changed()

	prompt, err := s.conn.SendPrompt(ctx, session, &protocol.PromptRequest{
		ID:                       protocol.NewOptID(in.ID),
		Text:                     protocol.NewOptString(in.Text),
		Delivery:                 deliveryOrQueue(in.Delivery),
		Attachments:              in.Attachments,
		HeldQueueDisposition:     optHeldQueueDisposition(in.HeldQueueDisposition),
		ExpectedHeldQueueItemIds: copyNonNilIDs(in.ExpectedHeldQueueItemIDs),
	})
	if err != nil {
		s.rollbackPrompt(session, in.ID)
		s.mu.Lock()
		delete(s.promptFlight, in.ID)
		s.mu.Unlock()
		result <- PromptResult{ClientID: in.ID, Err: err}
		return
	}
	out := PromptResult{ClientID: in.ID}
	if prompt != nil {
		message := prompt.Message
		inbox := prompt.Inbox
		out.Message, out.Inbox = &message, &inbox
	}
	// The overlay reconciles exactly once: the reply or the durable event
	// already replaced the pending entries with the same IDs, so this
	// upsert is a no-op then; otherwise it lands the authoritative rows.
	s.mu.Lock()
	if state, ok := s.sessions[session]; ok {
		if prompt != nil {
			state.projection.upsertMessage(prompt.Message)
			state.projection.upsertInbox(prompt.Inbox)
			// The reply's item may name a different ID than the overlay's;
			// its preview follows the item the queue now shows.
			if prompt.Inbox.Delivery == protocol.InboxDeliveryQueue &&
				prompt.Inbox.State == protocol.InboxStatePending {
				state.projection.stashPreview(prompt.Inbox.ID, prompt.Message.Text, prompt.Message.Attachments)
			}
		}
		delete(state.projection.PendingMessages, in.ID)
		delete(state.projection.PendingInbox, in.ID)
		trimMessagesLocked(&state.projection, s.core.limits)
	}
	delete(s.promptFlight, in.ID)
	s.mu.Unlock()
	s.core.changed()
	result <- out
}

// rollbackPrompt removes the optimistic entries a failed send inserted. An
// entry the durable event already reconciled stays: it is no longer
// optimistic.
func (s *ServerCore) rollbackPrompt(session protocol.ID, id protocol.ID) {
	s.mu.Lock()
	state, ok := s.sessions[session]
	if ok {
		if _, pending := state.projection.PendingMessages[id]; pending {
			removeMessage(&state.projection, id)
			delete(state.projection.PendingMessages, id)
		}
		if _, pending := state.projection.PendingInbox[id]; pending {
			removeInbox(&state.projection, id)
			delete(state.projection.PendingInbox, id)
		}
	}
	s.mu.Unlock()
	s.core.changed()
}

// ReplyPermission answers one pending permission ask through the
// double-submit overlay. The decision is mandatory: once, always, or
// reject. There is no dismiss path and no auto-approve path — an ask leaves
// pending only through a decision reply or the server's own resolution.
func (s *ServerCore) ReplyPermission(ctx context.Context, session, request protocol.ID, decision protocol.PermissionDecision, message string) <-chan ReplyResult {
	result := make(chan ReplyResult, 1)
	switch decision {
	case protocol.PermissionDecisionOnce, protocol.PermissionDecisionAlways, protocol.PermissionDecisionReject:
	default:
		result <- ReplyResult{Err: ErrInvalidDecision}
		return result
	}
	key := "p:" + string(request)
	s.mu.Lock()
	if _, flying := s.replyLocks[key]; flying {
		s.mu.Unlock()
		result <- ReplyResult{Err: ErrReplyInFlight}
		return result
	}
	ap, ok := s.asks[session]
	if !ok || findPermission(&ap.proj, request) == nil {
		s.mu.Unlock()
		result <- ReplyResult{Err: ErrAskNotPending}
		return result
	}
	s.replyLocks[key] = struct{}{}
	ap.proj.markReplying(request)
	s.mu.Unlock()
	s.core.changed()

	if !s.enqueue(func() {
		s.runReplyPermission(ctx, session, request, decision, message, key, result)
	}) {
		s.mu.Lock()
		if cur, ok := s.asks[session]; ok {
			cur.proj.clearReplying(request)
		}
		delete(s.replyLocks, key)
		s.mu.Unlock()
		result <- ReplyResult{Err: ErrUnknownServer}
	}
	return result
}

// runReplyPermission posts the reply and reconciles the documented failure
// shapes.
func (s *ServerCore) runReplyPermission(ctx context.Context, session, request protocol.ID,
	decision protocol.PermissionDecision, message, key string, result chan<- ReplyResult) {
	reply, err := s.conn.ReplyPermission(ctx, session, request, &protocol.PermissionReplyRequest{
		Decision: decision,
		Message:  optString(message),
	})
	s.mu.Lock()
	ap := s.asks[session]
	if ap != nil {
		ap.proj.clearReplying(request)
	}
	settle := ReplyResult{}
	switch {
	case err == nil:
		settle.Outcome = ReplyApplied
		if reply != nil {
			settle.SavedRules = append(settle.SavedRules, reply.SavedRules...)
		}
		if ap != nil {
			s.markSelfResolvedLocked(session, string(request))
			removePermission(&ap.proj, request)
		}
	case isAPI(err, http.StatusConflict, "already_replied"):
		settle.Outcome = ReplyAlreadyAnswered
		settle.Winner = winnerFromDetails(err)
		if ap != nil {
			s.markSelfResolvedLocked(session, string(request))
			removePermission(&ap.proj, request)
		}
	case isAPI(err, http.StatusConflict, "always_not_available"):
		settle.Outcome = ReplyAlwaysUnavailable
		settle.Resources = stringList(err, "resources")
		if ap != nil {
			ap.proj.markAlwaysUnavailable(request)
		}
	case isAPI(err, http.StatusNotFound, ""):
		settle.Outcome = ReplyGone
		if ap != nil {
			s.markSelfResolvedLocked(session, string(request))
			removePermission(&ap.proj, request)
		}
	case isAPI(err, http.StatusForbidden, "policy_denied"):
		settle.Outcome = ReplyPolicyDenied
		if ap != nil {
			s.markSelfResolvedLocked(session, string(request))
			removePermission(&ap.proj, request)
		}
	default:
		settle.Err = err
	}
	if ap != nil && settle.Err == nil {
		s.reconcileApprovalIntentLocked(session)
		s.pruneSessionAsksLocked(session)
	}
	delete(s.replyLocks, key)
	s.mu.Unlock()
	s.core.changed()
	result <- settle
}

// ReplyQuestion answers one pending question ask through the same
// double-submit overlay. A question carries no required flag, so a skip is
// always available.
func (s *ServerCore) ReplyQuestion(ctx context.Context, session, question protocol.ID, answers [][]string, dismissed bool, message string) <-chan ReplyResult {
	result := make(chan ReplyResult, 1)
	key := "q:" + string(question)
	s.mu.Lock()
	if _, flying := s.replyLocks[key]; flying {
		s.mu.Unlock()
		result <- ReplyResult{Err: ErrReplyInFlight}
		return result
	}
	ap, ok := s.asks[session]
	if !ok || findQuestion(&ap.proj, question) == nil {
		s.mu.Unlock()
		result <- ReplyResult{Err: ErrAskNotPending}
		return result
	}
	s.replyLocks[key] = struct{}{}
	ap.proj.markReplying(question)
	s.mu.Unlock()
	s.core.changed()

	if !s.enqueue(func() {
		s.runReplyQuestion(ctx, session, question, answers, dismissed, message, key, result)
	}) {
		s.mu.Lock()
		if cur, ok := s.asks[session]; ok {
			cur.proj.clearReplying(question)
		}
		delete(s.replyLocks, key)
		s.mu.Unlock()
		result <- ReplyResult{Err: ErrUnknownServer}
	}
	return result
}

// runReplyQuestion posts the reply and reconciles the documented failure
// shapes.
func (s *ServerCore) runReplyQuestion(ctx context.Context, session, question protocol.ID,
	answers [][]string, dismissed bool, message, key string, result chan<- ReplyResult) {
	_, err := s.conn.ReplyQuestion(ctx, session, question, &protocol.QuestionReplyRequest{
		Answers:   answers,
		Dismissed: protocol.NewOptBool(dismissed),
		Message:   optString(message),
	})
	s.mu.Lock()
	ap := s.asks[session]
	if ap != nil {
		ap.proj.clearReplying(question)
	}
	settle := ReplyResult{}
	switch {
	case err == nil:
		settle.Outcome = ReplyApplied
		if ap != nil {
			s.markSelfResolvedLocked(session, string(question))
			removeQuestion(&ap.proj, question)
		}
	case isAPI(err, http.StatusConflict, "already_replied"):
		settle.Outcome = ReplyAlreadyAnswered
		settle.Winner = winnerFromDetails(err)
		if ap != nil {
			s.markSelfResolvedLocked(session, string(question))
			removeQuestion(&ap.proj, question)
		}
	case isAPI(err, http.StatusNotFound, ""):
		settle.Outcome = ReplyGone
		if ap != nil {
			s.markSelfResolvedLocked(session, string(question))
			removeQuestion(&ap.proj, question)
		}
	default:
		// An invalid-answers 400 and every other failure leave the ask
		// pending for a corrected answer.
		settle.Err = err
	}
	if ap != nil && settle.Err == nil {
		s.reconcileApprovalIntentLocked(session)
		s.pruneSessionAsksLocked(session)
	}
	delete(s.replyLocks, key)
	s.mu.Unlock()
	s.core.changed()
	result <- settle
}

// Interrupt asks the session to stop through the interrupt overlay. One
// interrupt is in flight per session: a second call is refused without a
// second POST. The overlay clears when the POST settles, when the terminal
// execution event arrives, or when the next sync read supersedes it.
func (s *ServerCore) Interrupt(ctx context.Context, session protocol.ID) <-chan error {
	result := make(chan error, 1)
	s.mu.Lock()
	if _, flying := s.interrupting[session]; flying {
		s.mu.Unlock()
		result <- ErrInterruptInFlight
		return result
	}
	s.interrupting[session] = struct{}{}
	s.mu.Unlock()
	s.core.changed()

	if !s.enqueue(func() {
		err := s.conn.Interrupt(ctx, session)
		s.mu.Lock()
		delete(s.interrupting, session)
		s.mu.Unlock()
		s.core.changed()
		result <- err
	}) {
		s.mu.Lock()
		delete(s.interrupting, session)
		s.mu.Unlock()
		result <- ErrUnknownServer
	}
	return result
}

// optString builds an optional string, absent when empty.
func optString(value string) protocol.OptString {
	if value == "" {
		return protocol.OptString{}
	}
	return protocol.NewOptString(value)
}

// markSelfResolvedLocked records that one of this client's own replies
// settled the ask, so the reply event the server broadcasts for it never
// reads as handled elsewhere. The caller holds the store lock.
func (s *ServerCore) markSelfResolvedLocked(session protocol.ID, ask string) {
	if s.selfResolved == nil {
		s.selfResolved = map[string]struct{}{}
	}
	s.selfResolved[string(session)+":"+ask] = struct{}{}
}

// isAPI reports whether err is the server's API error with a status and, on
// a non-empty code, that code.
func isAPI(err error, status int, code string) bool {
	var api *clientkit.APIError
	if !errors.As(err, &api) {
		return false
	}
	if api.Status != status {
		return false
	}
	return code == "" || api.Code == code
}

// winnerFromDetails reads the winning reply a 409 already_replied carries.
func winnerFromDetails(err error) *Winner {
	var api *clientkit.APIError
	if !errors.As(err, &api) || api.Details == nil {
		return nil
	}
	winner := &Winner{}
	if value, ok := api.Details["actor"].(string); ok {
		winner.Actor = value
	}
	if value, ok := api.Details["message"].(string); ok {
		winner.Message = value
	}
	if value, ok := api.Details["decision"].(string); ok {
		winner.Decision = value
	}
	if value, ok := api.Details["at"].(float64); ok {
		winner.At = int64(value)
	}
	return winner
}

// stringList reads a string array from the error details.
func stringList(err error, key string) []string {
	var api *clientkit.APIError
	if !errors.As(err, &api) || api.Details == nil {
		return nil
	}
	raw, ok := api.Details[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if value, ok := item.(string); ok {
			out = append(out, value)
		}
	}
	return out
}
