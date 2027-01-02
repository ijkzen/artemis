package clientcore

import (
	"encoding/json"
	"strings"

	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/protocol"
)

// applyEventLocked reduces one envelope into a session projection with the
// (type, version) handlers. The caller has already checked a durable
// envelope's version and sequence, so every apply here is idempotent by
// entity ID rather than by sequence: whichever stream delivers first wins,
// and the other is a no-op.
//
// The caller holds the store lock. It reports whether the session was
// deleted, which ends its projection and summary row.
//
// Step events are deliberately no-ops: the approval sheet routes by request
// IDs, not by call state, and the wire Message carries the calls themselves.
// A tool call's user-visible effect arrives through its content part on the
// message and, while it runs, the permission or question ask.
func (s *ServerCore) applyEventLocked(state *sessionState, envelope protocol.EventEnvelope, version int64) (deleted bool) {
	data, err := protocol.DecodeEventData(envelope.Type, version, envelope.Data)
	if err != nil {
		// A known type whose payload does not decode here: durable events
		// were version-checked above, so this is a transient shape this
		// build cannot interpret. Transient facts are never replayed, so
		// skip rather than guess.
		return false
	}
	sp := &state.projection
	session := sp.Session.ID
	if protocol.IsTurnTimingEvent(envelope.Type) {
		if state.turnBook == nil {
			timings := make([]protocol.TurnTiming, 0, len(sp.TurnTimings))
			for _, timing := range sp.TurnTimings {
				timings = append(timings, timing)
			}
			state.turnBook = protocol.NewTurnTimingBookFromTimings(timings)
		}
		state.turnBook.Apply(envelope.Created, data)
		sp.TurnTimings = state.turnBook.Map()
	}
	switch payload := data.(type) {
	case *protocol.SessionRenamedData:
		sp.Session.Title = payload.Title
		sp.Session.Updated = envelope.Created
	case *protocol.WorktreeSessionCreatedData:
		var seq int64
		if meta, ok := envelope.Durable.Get(); ok {
			seq = meta.Seq
		}
		exists := false
		for _, m := range sp.WorktreeMarkers {
			if seq != 0 && m.Seq == seq {
				exists = true
				break
			}
		}
		if !exists {
			marker := protocol.WorktreeMarker{
				Seq:          seq,
				WorktreePath: payload.WorktreePath,
				Sha:          payload.SHA,
				Created:      envelope.Created,
			}
			if payload.Ref != "" {
				marker.Ref = protocol.NewOptString(payload.Ref)
			}
			if payload.Output != "" {
				marker.Output = protocol.NewOptString(payload.Output)
			}
			if payload.CopiedFiles != 0 {
				marker.CopiedFiles = protocol.NewOptInt64(payload.CopiedFiles)
			}
			sp.WorktreeMarkers = append(sp.WorktreeMarkers, marker)
		}
	case *protocol.SessionMovedData:
		sp.Session.Directory = payload.Directory
		sp.Session.WorktreeRoot = protocol.OptString{}
		sp.Session.DirectoryAvailable = protocol.OptBool{}
		sp.Session.Updated = envelope.Created
	case *protocol.SessionModelChangedData:
		if payload.Override {
			// A subagent-level selection never restates the root's model.
			return false
		}
		sp.Session.Model = protocol.NewOptString(payload.Model)
		sp.Session.Updated = envelope.Created
	case *protocol.SessionAgentChangedData:
		// An empty selection clears the profile; the turn pins the server's
		// configured default when the session names none.
		sp.Session.AgentID = protocol.NewOptString(payload.Agent)
		sp.Session.Updated = envelope.Created
	case *protocol.SessionDeletedData:
		s.summaries.remove(session)
		delete(s.sessions, session)
		delete(s.syncErrors, session)
		return true
	case *protocol.MessageCreatedData:
		message := protocol.Message{
			ID:          protocol.ID(payload.MessageID),
			Role:        payload.Role,
			Text:        payload.Text,
			Status:      protocol.MessageStatusComplete,
			Attachments: wireAttachments(payload.Attachments),
			Created:     envelope.Created,
		}
		if payload.Notice != "" {
			message.Notice = protocol.NewOptString(payload.Notice)
		}
		if payload.Description != "" {
			message.Description = protocol.NewOptString(payload.Description)
		}
		if len(payload.Metadata) > 0 {
			var metadata protocol.MessageMetadata
			if err := json.Unmarshal(payload.Metadata, &metadata); err == nil && metadata != nil {
				message.Metadata = protocol.NewOptMessageMetadata(metadata)
			}
		}
		if payload.Source != "" {
			// The command the server expanded the prompt from: the
			// transcript's authority for the message's command badge.
			message.Source = protocol.NewOptString(payload.Source)
			if sp.CommandSources == nil {
				sp.CommandSources = map[protocol.ID]string{}
			}
			sp.CommandSources[message.ID] = payload.Source
		}
		sp.upsertMessage(message)
		// The optimistic prompt overlay reconciles exactly once: whichever
		// of the reply and the event lands first replaces it, and the
		// other is a no-op.
		delete(sp.PendingMessages, protocol.ID(payload.MessageID))
		delete(sp.PendingInbox, protocol.ID(payload.MessageID))
		trimMessagesLocked(sp, s.core.limits)
	case *protocol.MessageStartedData:
		sp.upsertMessage(protocol.Message{
			ID:      protocol.ID(payload.MessageID),
			Role:    protocol.MessageRoleAssistant,
			Status:  protocol.MessageStatusStreaming,
			Step:    protocol.NewOptInt64(payload.Step),
			Created: envelope.Created,
		})
		// The feed may have streamed this message's deltas before the ledger
		// delivered the started event: the streaming view they built must
		// survive the durable event, or its deduped ledger copy can never
		// rebuild it. A started event for another message takes the view
		// over, as before.
		if sp.Streaming == nil || sp.Streaming.MessageID != protocol.ID(payload.MessageID) {
			sp.Streaming = &protocol.ActiveMessage{MessageID: protocol.ID(payload.MessageID)}
		}
	case *protocol.MessageDeltaData:
		// A delta whose started event went unseen opens the streaming view,
		// so a client that joined mid-stream still shows the text.
		if sp.Streaming == nil {
			sp.Streaming = &protocol.ActiveMessage{MessageID: protocol.ID(payload.MessageID)}
		}
		if sp.Streaming.MessageID == protocol.ID(payload.MessageID) {
			sp.Streaming.Text += payload.Text
		}
	case *protocol.MessageReasoningDeltaData:
		// Reasoning arrives before the message's text; a client that joined
		// mid-thought still shows it once the started event is missed.
		if sp.Streaming == nil {
			sp.Streaming = &protocol.ActiveMessage{MessageID: protocol.ID(payload.MessageID)}
		}
		if sp.Streaming.MessageID == protocol.ID(payload.MessageID) {
			sp.Streaming.Reasoning = protocol.NewOptString(sp.Streaming.Reasoning.Or("") + payload.Text)
		}
	case *protocol.MessageCompletedData:
		message := protocol.Message{
			ID:      protocol.ID(payload.MessageID),
			Role:    protocol.MessageRoleAssistant,
			Text:    payload.Text,
			Status:  protocol.MessageStatusComplete,
			Created: envelope.Created,
		}
		if payload.Usage != nil {
			message.Usage = protocol.NewOptUsage(wireUsage(payload.Usage))
		}
		// The completed message carries the reasoning the provider recorded;
		// a call the log applied before the completion stays with it.
		message.Reasoning = wireReasoning(payload.Reasoning)
		if existing := findMessage(sp.Messages, message.ID); existing != nil {
			message.ToolCalls = existing.ToolCalls
		}
		// upsertMessage preserves the created time and step the started
		// event recorded.
		sp.upsertMessage(message)
		if sp.Streaming != nil && sp.Streaming.MessageID == message.ID {
			sp.Streaming = nil
		}
		trimMessagesLocked(sp, s.core.limits)
	case *protocol.ToolCalledData:
		sp.applyToolCalled(payload)
	case *protocol.ToolSuccessData:
		sp.settleToolCall(payload.ToolCallID, func(call *protocol.ToolCall) {
			call.Status = protocol.ToolCallStatusSuccess
			call.Content = protocol.ToolContentFrom(payload.Content)
			if len(payload.Metadata) > 0 {
				var metadata protocol.ToolCallMetadata
				if err := json.Unmarshal(payload.Metadata, &metadata); err == nil && metadata != nil {
					call.Metadata = protocol.NewOptToolCallMetadata(metadata)
				}
			}
			call.DurationMs = protocol.NewOptInt64(payload.DurationMs)
		})
	case *protocol.ToolFailedData:
		sp.settleToolCall(payload.ToolCallID, func(call *protocol.ToolCall) {
			call.Status = protocol.ToolCallStatusFailed
			call.Error = protocol.NewOptToolCallError(protocol.ToolCallError{
				Type: payload.Error.Type, Message: payload.Error.Message,
			})
			if len(payload.Content) > 0 {
				call.Content = protocol.ToolContentFrom(payload.Content)
			}
			call.DurationMs = protocol.NewOptInt64(payload.DurationMs)
		})
	case *protocol.ToolProgressData:
		sp.applyToolProgress(payload)
	case *protocol.InboxEnqueuedData:
		item := protocol.InboxItem{
			ID:        protocol.ID(payload.ItemID),
			MessageID: protocol.ID(payload.MessageID),
			Delivery:  payload.Delivery,
			State:     protocol.InboxStatePending,
			Created:   envelope.Created,
		}
		if payload.SourceType != "" {
			source := protocol.InboxSource{Type: payload.SourceType}
			switch payload.SourceType {
			case "job":
				source.JobID = protocol.NewOptID(protocol.ID(payload.SourceID))
			case "subagent":
				source.SubagentID = protocol.NewOptID(protocol.ID(payload.SourceID))
			default:
				source.CommandID = protocol.NewOptString(payload.SourceID)
			}
			item.Source = protocol.NewOptInboxSource(source)
		}
		sp.upsertInbox(item)
		stashInboxPreview(sp, protocol.ID(payload.ItemID), protocol.ID(payload.MessageID))
		delete(sp.PendingInbox, protocol.ID(payload.ItemID))
		// A real user prompt closes the previous activity batch's detail
		// list; completion notes from jobs and subagents are system input.
		if payload.SourceType != "job" && payload.SourceType != inboxSourceSubagent {
			sp.Activity.SummaryDismissedAt = envelope.Created
		}
		if payload.SourceType == inboxSourceSubagent {
			s.core.fireAttention(s, session, AttentionSubagentReturned, "")
		}
	case *protocol.InboxDeliveredData:
		if item := findInbox(sp.Inbox, protocol.ID(payload.ItemID)); item != nil {
			item.State = protocol.InboxStateDelivering
		}
		// The delivered prompt belongs to the transcript now, where the
		// message itself carries the display.
		delete(sp.InboxPreviews, protocol.ID(payload.ItemID))
	case *protocol.InboxConsumedData:
		removeInbox(sp, protocol.ID(payload.ItemID))
		delete(sp.InboxPreviews, protocol.ID(payload.ItemID))
	case *protocol.InboxResetData:
		if item := findInbox(sp.Inbox, protocol.ID(payload.ItemID)); item != nil {
			item.State = protocol.InboxStatePending
		}
		// The item waits in the queue again; the queue panel needs its text
		// whether or not the message still sits in the bounded list.
		if item := findInbox(sp.Inbox, protocol.ID(payload.ItemID)); item != nil {
			stashInboxPreview(sp, item.ID, item.MessageID)
		}
	case *protocol.InboxRemovedData:
		// The withdrawn prompt leaves the conversation with its item: the
		// transcript never shows a prompt that was never delivered.
		removeInbox(sp, protocol.ID(payload.ItemID))
		removeMessage(sp, protocol.ID(payload.MessageID))
		delete(sp.InboxPreviews, protocol.ID(payload.ItemID))
		delete(sp.PendingMessages, protocol.ID(payload.MessageID))
		delete(sp.PendingInbox, protocol.ID(payload.ItemID))
	case *protocol.InboxEditedData:
		if message := findMessage(sp.Messages, protocol.ID(payload.MessageID)); message != nil {
			message.Text = payload.Text
			message.Attachments = wireAttachments(payload.Attachments)
		}
		if sp.InboxPreviews == nil {
			sp.InboxPreviews = map[protocol.ID]InboxPreview{}
		}
		sp.InboxPreviews[protocol.ID(payload.ItemID)] = InboxPreview{
			Text:        payload.Text,
			Attachments: wireAttachments(payload.Attachments),
		}
	case *protocol.InboxPromotedData:
		// The promoted item is the queue's head now.
		reorderInboxItem(sp, protocol.ID(payload.ItemID), 0)
	case *protocol.InboxReorderedData:
		for i, itemID := range payload.Items {
			reorderInboxItem(sp, protocol.ID(itemID), i)
		}
	case *protocol.InboxPausedData:
		sp.Session.InboxPaused = protocol.NewOptBool(true)
		sp.Session.InboxPauseReason = protocol.NewOptSessionInboxPauseReason(
			protocol.SessionInboxPauseReason(payload.Reason))
	case *protocol.InboxResumedData:
		sp.Session.InboxPaused = protocol.NewOptBool(false)
		sp.Session.InboxPauseReason = protocol.OptSessionInboxPauseReason{}
	case *protocol.InboxLockedData:
		if item := findInbox(sp.Inbox, protocol.ID(payload.ItemID)); item != nil {
			item.EditLock = protocol.NewOptInboxItemEditLock(protocol.InboxItemEditLock{Editor: payload.Editor})
		}
	case *protocol.InboxUnlockedData:
		if item := findInbox(sp.Inbox, protocol.ID(payload.ItemID)); item != nil {
			item.EditLock = protocol.OptInboxItemEditLock{}
		}
	case *protocol.JobUpdatedData:
		sp.applyActivityEvent(payload, envelope.Created)
	case *protocol.ExecutionStartedData:
		// The started event's ID names the execution.
		sp.Execution = &protocol.ExecutionState{
			ID:      protocol.ID(envelope.ID),
			Status:  protocol.ExecutionStatusRunning,
			Started: envelope.Created,
		}
		sp.Session.Status = protocol.SessionStatusBusy
		sp.Session.Updated = envelope.Created
		sp.Streaming = nil
		delete(s.interrupting, session)
	case *protocol.ExecutionSucceededData:
		s.closeExecutionLocked(sp, protocol.ExecutionStatusSucceeded, protocol.OptInterruptReason{}, "", "", envelope)
		s.core.fireAttention(s, session, AttentionExecutionFinished, "")
	case *protocol.ExecutionFailedData:
		s.closeExecutionLocked(sp, protocol.ExecutionStatusFailed, protocol.OptInterruptReason{}, payload.Code, payload.Message, envelope)
		s.core.fireAttention(s, session, AttentionExecutionFailed, "")
	case *protocol.ExecutionInterruptedData:
		reason := protocol.NewOptInterruptReason(payload.Reason)
		s.closeExecutionLocked(sp, protocol.ExecutionStatusInterrupted, reason, "", "", envelope)
		s.core.fireAttention(s, session, AttentionExecutionInterrupted, "")
	case *protocol.QuestionAskedData:
		sp.upsertQuestion(wireQuestion(payload.Question))
		s.reconcileApprovalIntentLocked(session)
	case *protocol.QuestionRepliedData:
		if !s.selfSettledLocked(session, payload.QuestionID) {
			sp.recordQuestionResolution(payload)
		}
		removeQuestion(sp, protocol.ID(payload.QuestionID))
		s.reconcileApprovalIntentLocked(session)
	case *protocol.QuestionCancelledData:
		sp.recordCancellation(protocol.ID(payload.QuestionID), payload.Reason)
		removeQuestion(sp, protocol.ID(payload.QuestionID))
		s.reconcileApprovalIntentLocked(session)
	case *protocol.PermissionAskedData:
		request := wirePermissionRequest(payload.Request)
		sp.upsertPermission(request)
		if request.Required {
			sp.markAlwaysUnavailable(request.ID)
		}
		s.reconcileApprovalIntentLocked(session)
	case *protocol.PermissionRepliedData:
		if !s.selfSettledLocked(session, payload.RequestID) {
			sp.recordPermissionResolution(payload)
		}
		removePermission(sp, protocol.ID(payload.RequestID))
		s.reconcileApprovalIntentLocked(session)
	case *protocol.PermissionCancelledData:
		sp.recordCancellation(protocol.ID(payload.RequestID), payload.Reason)
		removePermission(sp, protocol.ID(payload.RequestID))
		s.reconcileApprovalIntentLocked(session)
	case *protocol.TodoUpdatedData:
		todos := make([]protocol.TodoItem, len(payload.Todos))
		for i, item := range payload.Todos {
			todos[i] = protocol.TodoItem{
				ID:      protocol.ID(item.ID),
				Content: item.Content,
				Status:  protocol.TodoStatus(item.Status),
			}
		}
		sp.Todos = todos
	case *protocol.SessionSkillActivatedData:
		sp.Skill = payload.SkillID
	case *protocol.SessionCompactingData:
		if payload.Active {
			sp.Compacting = &ActiveCompaction{Trigger: payload.Trigger, Started: envelope.Created}
		} else {
			sp.Compacting = nil
		}
	case *protocol.SessionCompactionStartedData:
		sp.Compacting = &ActiveCompaction{Trigger: payload.Trigger, Started: envelope.Created}
		record := protocol.Compaction{
			ID:                         protocol.ID(payload.CompactionID),
			Agent:                      payload.Agent,
			Trigger:                    payload.Trigger,
			Status:                     protocol.NewOptCompactionStatus(protocol.CompactionStatusRunning),
			Summary:                    payload.Summary,
			Recent:                     protocol.NewOptString(payload.Recent),
			Model:                      protocol.NewOptString(payload.Model),
			InputID:                    protocol.NewOptString(payload.InputID),
			FirstKeptMessageID:         payload.FirstKeptMessageID,
			SummarizedThroughMessageID: payload.SummarizedThroughMessageID,
			BeforeTokens:               payload.BeforeTokens,
			Created:                    envelope.Created,
		}
		upsertCompactionProjection(sp, record)
		return false
	case *protocol.SessionCompactedData:
		sp.Compacting = nil
		record := protocol.Compaction{
			ID:                         protocol.ID(payload.CompactionID),
			Agent:                      payload.Agent,
			Trigger:                    payload.Trigger,
			Status:                     protocol.NewOptCompactionStatus(protocol.CompactionStatusCompleted),
			Summary:                    payload.Summary,
			Recent:                     protocol.NewOptString(payload.Recent),
			Model:                      protocol.NewOptString(payload.Model),
			InputID:                    protocol.NewOptString(payload.InputID),
			FirstKeptMessageID:         payload.FirstKeptMessageID,
			SummarizedThroughMessageID: payload.SummarizedThroughMessageID,
			BeforeTokens:               payload.BeforeTokens,
			AfterTokens:                payload.AfterTokens,
			Created:                    envelope.Created,
		}
		if payload.Usage != nil {
			record.Usage = protocol.NewOptUsage(compactionUsage(payload.Usage))
		}
		upsertCompactionProjection(sp, record)
		return false
	case *protocol.SessionCompactionFailedData:
		sp.Compacting = nil
		record := protocol.Compaction{
			ID:                         protocol.ID(payload.CompactionID),
			Agent:                      payload.Agent,
			Trigger:                    payload.Trigger,
			Status:                     protocol.NewOptCompactionStatus(protocol.CompactionStatusFailed),
			Summary:                    "",
			Recent:                     protocol.NewOptString(""),
			Model:                      protocol.NewOptString(payload.Model),
			InputID:                    protocol.NewOptString(payload.InputID),
			ErrorCode:                  protocol.NewOptString(payload.ErrorCode),
			ErrorMessage:               protocol.NewOptString(payload.ErrorMessage),
			FirstKeptMessageID:         payload.FirstKeptMessageID,
			SummarizedThroughMessageID: payload.SummarizedThroughMessageID,
			BeforeTokens:               payload.BeforeTokens,
			AfterTokens:                payload.AfterTokens,
			Created:                    envelope.Created,
		}
		if payload.Usage != nil {
			record.Usage = protocol.NewOptUsage(compactionUsage(payload.Usage))
		}
		for _, existing := range sp.Compactions {
			if existing.ID == record.ID {
				record.Summary = existing.Summary
				record.Recent = existing.Recent
				record.Created = existing.Created
				break
			}
		}
		upsertCompactionProjection(sp, record)
		return false
	case *protocol.SessionRevertCommittedData:
		// Historical compatibility: older logs may contain committed reverts.
		truncateAtBoundary(sp, payload)
		if len(sp.TurnTimings) > 0 {
			live := make(map[string]protocol.TurnTiming)
			for _, message := range sp.Messages {
				if timing, ok := sp.TurnTimings[string(message.ID)]; ok {
					live[string(message.ID)] = timing
				}
			}
			sp.TurnTimings = live
			timings := make([]protocol.TurnTiming, 0, len(live))
			for _, timing := range live {
				timings = append(timings, timing)
			}
			state.turnBook = protocol.NewTurnTimingBookFromTimings(timings)
		}
	case *protocol.SessionRevertClearedData:
		// Legacy staged reverts are not projected into client state.
	case *protocol.LogSyncedData:
		if payload.Watermark > sp.Watermark {
			sp.Watermark = payload.Watermark
		}
	case *protocol.StepStartedData, *protocol.StepEndedData:
		// No-op: the approval sheet routes by request IDs, not by call state.
	default:
		// A known type this reducer does not handle yet: skip.
	}
	return false
}

// closeExecutionLocked settles the running execution with its terminal fact
// and idles the session. A terminal fact applies once: an execution already
// terminal with the same ID is left alone.
func (s *ServerCore) closeExecutionLocked(sp *SessionProjection, status protocol.ExecutionStatus,
	reason protocol.OptInterruptReason, code, message string, envelope protocol.EventEnvelope) {
	if sp.Execution != nil && sp.Execution.Status != protocol.ExecutionStatusRunning {
		return // exactly one terminal fact per execution
	}
	if sp.Execution == nil {
		sp.Execution = &protocol.ExecutionState{
			ID:      protocol.ID(envelope.ID),
			Status:  status,
			Reason:  reason,
			Started: envelope.Created,
		}
	} else {
		sp.Execution.Status = status
		sp.Execution.Reason = reason
		sp.Execution.Ended = protocol.NewOptInt64(envelope.Created)
	}
	if code != "" {
		sp.Execution.Code = protocol.NewOptString(code)
	}
	if message != "" {
		sp.Execution.Message = protocol.NewOptString(message)
	}
	// The session's own status mirrors the terminal fact: a failed
	// execution leaves the row failed until the next run opens, while a
	// completed or interrupted one goes back to idle — the user's own stop
	// never reads as failure.
	if status == protocol.ExecutionStatusFailed {
		sp.Session.Status = protocol.SessionStatusFailed
	} else {
		sp.Session.Status = protocol.SessionStatusIdle
	}
	sp.Session.Updated = envelope.Created
	sp.Streaming = nil
	delete(s.interrupting, sp.Session.ID)
}

// upsertMessage replaces the message with the same ID or appends it,
// preserving the created time and step an earlier fact recorded.
func (sp *SessionProjection) upsertMessage(message protocol.Message) {
	if existing := findMessage(sp.Messages, message.ID); existing != nil {
		created, step := existing.Created, existing.Step
		*existing = message
		existing.Created = created
		existing.Step = step
		return
	}
	sp.Messages = append(sp.Messages, message)
}

// applyToolCalled appends the call to the assistant message that emitted it,
// as its running content part. A message the projection no longer carries —
// the bounds trimmed it — drops the call with it: the client carries a
// bounded window of the conversation, not the log.
func (sp *SessionProjection) applyToolCalled(payload *protocol.ToolCalledData) {
	call := protocol.ToolCall{
		ToolCallID: payload.ToolCallID,
		Tool:       payload.Tool,
		Status:     protocol.ToolCallStatusRunning,
	}
	if payload.Title != "" {
		call.Title = protocol.NewOptString(payload.Title)
	}
	if len(payload.Input) > 0 {
		var input protocol.ToolCallInput
		if err := json.Unmarshal(payload.Input, &input); err == nil && input != nil {
			call.Input = protocol.NewOptToolCallInput(input)
		}
	}
	if existing := findMessage(sp.Messages, protocol.ID(payload.MessageID)); existing != nil {
		calls := append(append([]protocol.ToolCall(nil), existing.ToolCalls...), call)
		existing.ToolCalls = calls
	}
}

// settleToolCall applies one terminal fact to the call the projection
// carries, replacing the call's slice so a projection copy never aliases
// the backing array. A call the projection holds nothing of is skipped: the
// bounds dropped its message, or the ledger delivered the result first.
func (sp *SessionProjection) settleToolCall(callID string, apply func(*protocol.ToolCall)) {
	for i := range sp.Messages {
		for j := range sp.Messages[i].ToolCalls {
			if sp.Messages[i].ToolCalls[j].ToolCallID == callID {
				calls := append([]protocol.ToolCall(nil), sp.Messages[i].ToolCalls...)
				apply(&calls[j])
				sp.Messages[i].ToolCalls = calls
				return
			}
		}
	}
}

// maxToolProgressTextBytes bounds the accumulated live output preview one
// running tool call carries from progress deltas.
const maxToolProgressTextBytes = 256 << 10

// applyToolProgress reduces a transient session.tool.progress onto a running
// call's preview content and metadata. Late progress arriving after a
// terminal fact (or for a call outside the projection window) is ignored, so
// progress never reopens or mutates a settled call.
func (sp *SessionProjection) applyToolProgress(payload *protocol.ToolProgressData) {
	if payload.ToolCallID == "" {
		return
	}
	sp.settleToolCall(payload.ToolCallID, func(call *protocol.ToolCall) {
		if call.Status != protocol.ToolCallStatusRunning {
			return
		}
		if len(payload.Metadata) > 0 {
			var incoming protocol.ToolCallMetadata
			if err := json.Unmarshal(payload.Metadata, &incoming); err == nil && len(incoming) > 0 {
				merged := make(protocol.ToolCallMetadata, len(call.Metadata.Value)+len(incoming))
				for key, value := range call.Metadata.Value {
					merged[key] = append(jx.Raw(nil), value...)
				}
				for key, value := range incoming {
					merged[key] = append(jx.Raw(nil), value...)
				}
				call.Metadata = protocol.NewOptToolCallMetadata(merged)
			}
		}
		if payload.Delta != "" {
			delta := payload.Delta
			content := append([]protocol.ToolContent(nil), call.Content...)
			if len(content) > 0 && content[len(content)-1].Type == "text" {
				last := content[len(content)-1]
				text := last.Text.Or("") + delta
				if len(text) > maxToolProgressTextBytes {
					text = strings.ToValidUTF8(text[:maxToolProgressTextBytes], "")
				}
				last.Text = protocol.NewOptString(text)
				content[len(content)-1] = last
			} else {
				if len(delta) > maxToolProgressTextBytes {
					delta = strings.ToValidUTF8(delta[:maxToolProgressTextBytes], "")
				}
				content = append(content, protocol.ToolContent{Type: "text", Text: protocol.NewOptString(delta)})
			}
			call.Content = content
		}
	})
}

// upsertInbox replaces the item with the same ID or appends it.
func (sp *SessionProjection) upsertInbox(item protocol.InboxItem) {
	for i, existing := range sp.Inbox {
		if existing.ID == item.ID {
			sp.Inbox[i] = item
			return
		}
	}
	sp.Inbox = append(sp.Inbox, item)
}

// upsertQuestion replaces the ask with the same ID or appends it.
func (sp *SessionProjection) upsertQuestion(question protocol.Question) {
	for i, existing := range sp.Questions {
		if existing.ID == question.ID {
			sp.Questions[i] = question
			return
		}
	}
	sp.Questions = append(sp.Questions, question)
}

// upsertPermission replaces the ask with the same ID or appends it.
func (sp *SessionProjection) upsertPermission(request protocol.PermissionRequest) {
	for i, existing := range sp.Permissions {
		if existing.ID == request.ID {
			sp.Permissions[i] = request
			return
		}
	}
	sp.Permissions = append(sp.Permissions, request)
}

// markAlwaysUnavailable disables the Always option for one request.
func (sp *SessionProjection) markAlwaysUnavailable(id protocol.ID) {
	if sp.AlwaysUnavailable == nil {
		sp.AlwaysUnavailable = map[protocol.ID]struct{}{}
	}
	sp.AlwaysUnavailable[id] = struct{}{}
}

// markPendingMessage names one optimistic message a send inserted.
func (sp *SessionProjection) markPendingMessage(id protocol.ID) {
	if sp.PendingMessages == nil {
		sp.PendingMessages = map[protocol.ID]struct{}{}
	}
	sp.PendingMessages[id] = struct{}{}
}

// markPendingInbox names one optimistic inbox item a send inserted.
func (sp *SessionProjection) markPendingInbox(id protocol.ID) {
	if sp.PendingInbox == nil {
		sp.PendingInbox = map[protocol.ID]struct{}{}
	}
	sp.PendingInbox[id] = struct{}{}
}

// markReplying names one ask whose reply is in flight.
func (sp *SessionProjection) markReplying(id protocol.ID) {
	if sp.ReplyingRequests == nil {
		sp.ReplyingRequests = map[protocol.ID]struct{}{}
	}
	sp.ReplyingRequests[id] = struct{}{}
}

// clearReplying drops one ask's replying mark.
func (sp *SessionProjection) clearReplying(id protocol.ID) {
	if sp.ReplyingRequests != nil {
		delete(sp.ReplyingRequests, id)
	}
}

// findPermission locates a pending permission request by ID.
func findPermission(sp *SessionProjection, id protocol.ID) *protocol.PermissionRequest {
	for i := range sp.Permissions {
		if sp.Permissions[i].ID == id {
			return &sp.Permissions[i]
		}
	}
	return nil
}

// findQuestion locates a pending question by ID.
func findQuestion(sp *SessionProjection, id protocol.ID) *protocol.Question {
	for i := range sp.Questions {
		if sp.Questions[i].ID == id {
			return &sp.Questions[i]
		}
	}
	return nil
}

// removeMessage drops one message by ID.
func removeMessage(sp *SessionProjection, id protocol.ID) {
	kept := sp.Messages[:0]
	for _, message := range sp.Messages {
		if message.ID != id {
			kept = append(kept, message)
		}
	}
	sp.Messages = kept
}

// trimMessagesLocked bounds a projection's messages while it mutates.
func trimMessagesLocked(sp *SessionProjection, limits Limits) {
	sp.Messages = trimMessages(sp.Messages, limits)
}

// findMessage locates a message by ID.
func findMessage(messages []protocol.Message, id protocol.ID) *protocol.Message {
	for i := range messages {
		if messages[i].ID == id {
			return &messages[i]
		}
	}
	return nil
}

// findInbox locates an inbox item by ID.
func findInbox(items []protocol.InboxItem, id protocol.ID) *protocol.InboxItem {
	for i := range items {
		if items[i].ID == id {
			return &items[i]
		}
	}
	return nil
}

// stashInboxPreview records a pending queue item's display payload from the
// message it admitted, so the queue panel keeps its text and attachment names
// even when the message leaves the bounded message list. The item and its
// message carry the same ID on the wire, but the join is by the message ID
// and the stash is keyed by the item's.
func stashInboxPreview(sp *SessionProjection, itemID, messageID protocol.ID) {
	message := findMessage(sp.Messages, messageID)
	if message == nil {
		return
	}
	attachments := make([]protocol.Attachment, len(message.Attachments))
	copy(attachments, message.Attachments)
	if sp.InboxPreviews == nil {
		sp.InboxPreviews = map[protocol.ID]InboxPreview{}
	}
	sp.InboxPreviews[itemID] = InboxPreview{Text: message.Text, Attachments: attachments}
}

// reorderInboxItem moves one inbox item to the given position among the
// pending items, leaving delivering and consumed entries alone.
func reorderInboxItem(sp *SessionProjection, id protocol.ID, to int) {
	if to < 0 || len(sp.Inbox) < 2 {
		return
	}
	from := -1
	for i := range sp.Inbox {
		if sp.Inbox[i].ID == id {
			from = i
			break
		}
	}
	if from < 0 {
		return
	}
	// The position counts pending items only; the item's neighbors in the
	// wire order are whichever pending rows surround the target slot.
	pending := make([]int, 0, len(sp.Inbox))
	for i := range sp.Inbox {
		if sp.Inbox[i].State == protocol.InboxStatePending {
			pending = append(pending, i)
		}
	}
	if len(pending) == 0 {
		return
	}
	current := -1
	for i, index := range pending {
		if index == from {
			current = i
			break
		}
	}
	if current < 0 || current == to || to >= len(pending) {
		return
	}
	// Map the pending-slot position back to a slice position: the item lands
	// just before the pending item that holds that slot now.
	slot := pending[to]
	if to > current {
		// Moving down: the slot's occupant shifts first, so the item lands
		// after it.
		if slot+1 > len(sp.Inbox) {
			slot = len(sp.Inbox)
		}
		item := sp.Inbox[from]
		sp.Inbox = append(sp.Inbox[:from], sp.Inbox[from+1:]...)
		if slot > from {
			slot--
		}
		sp.Inbox = append(sp.Inbox[:slot], append([]protocol.InboxItem{item}, sp.Inbox[slot:]...)...)
		return
	}
	item := sp.Inbox[from]
	sp.Inbox = append(sp.Inbox[:from], sp.Inbox[from+1:]...)
	if slot > from {
		slot--
	}
	sp.Inbox = append(sp.Inbox[:slot], append([]protocol.InboxItem{item}, sp.Inbox[slot:]...)...)
}

// removeInbox drops one inbox item by ID.
func removeInbox(sp *SessionProjection, id protocol.ID) {
	kept := sp.Inbox[:0]
	for _, item := range sp.Inbox {
		if item.ID != id {
			kept = append(kept, item)
		}
	}
	sp.Inbox = kept
}

// removeQuestion drops one pending question by ID.
func removeQuestion(sp *SessionProjection, id protocol.ID) {
	kept := sp.Questions[:0]
	for _, question := range sp.Questions {
		if question.ID != id {
			kept = append(kept, question)
		}
	}
	sp.Questions = kept
}

// recordQuestionResolution remembers a question a reply event resolved,
// unless this client's own reply is in flight for it: the reply's own result
// carries the winner then, and a watched resolution says "handled elsewhere".
func (sp *SessionProjection) recordQuestionResolution(payload *protocol.QuestionRepliedData) {
	id := protocol.ID(payload.QuestionID)
	if _, ours := sp.ReplyingRequests[id]; ours {
		return
	}
	resolved := ResolvedAsk{Actor: payload.Actor, ClientID: payload.ClientID}
	if payload.Dismissed {
		resolved.Dismissed = true
	} else if len(payload.Answers) > 0 {
		resolved.Answered = strings.Join(nonEmpty(payload.Answers[0]), ", ")
	}
	sp.recordResolution(id, resolved)
}

// recordPermissionResolution remembers a permission request a reply event
// resolved, with the same own-reply guard as a question's.
func (sp *SessionProjection) recordPermissionResolution(payload *protocol.PermissionRepliedData) {
	id := protocol.ID(payload.RequestID)
	if _, ours := sp.ReplyingRequests[id]; ours {
		return
	}
	sp.recordResolution(id, ResolvedAsk{
		Decision: payload.Decision, Actor: payload.Actor, ClientID: payload.ClientID,
	})
}

// recordCancellation remembers an ask the server ended without a reply.
func (sp *SessionProjection) recordCancellation(id protocol.ID, reason string) {
	if _, ours := sp.ReplyingRequests[id]; ours {
		return
	}
	sp.recordResolution(id, ResolvedAsk{Cancelled: true, Reason: reason})
}

// recordResolution records one resolution fact.
func (sp *SessionProjection) recordResolution(id protocol.ID, resolved ResolvedAsk) {
	if sp.Resolved == nil {
		sp.Resolved = map[protocol.ID]ResolvedAsk{}
	}
	sp.Resolved[id] = resolved
}

// nonEmpty keeps a reply's own values, dropping the empty strings the wire
// pads an unanswered prompt's array with.
func nonEmpty(values []string) []string {
	out := values[:0]
	for _, value := range values {
		if value != "" {
			out = append(out, value)
		}
	}
	return out
}

// selfSettledLocked reports whether one of this client's own replies
// settled the ask. The caller holds the store lock.
func (s *ServerCore) selfSettledLocked(session protocol.ID, ask string) bool {
	_, ok := s.selfResolved[string(session)+":"+ask]
	return ok
}

// removePermission drops one pending permission request by ID.
func removePermission(sp *SessionProjection, id protocol.ID) {
	kept := sp.Permissions[:0]
	for _, request := range sp.Permissions {
		if request.ID != id {
			kept = append(kept, request)
		}
	}
	sp.Permissions = kept
	if sp.AlwaysUnavailable != nil {
		delete(sp.AlwaysUnavailable, id)
	}
}

// reconcileApprovalIntentLocked keeps the session's approval intent in step
// with its pending asks: one fires while any ask is pending, and the last
// resolution clears it. The caller holds the store lock.
func (s *ServerCore) reconcileApprovalIntentLocked(session protocol.ID) {
	state, ok := s.sessions[session]
	if !ok {
		s.core.clearAttentionKind(s.id, session, AttentionApproval)
		return
	}
	sp := &state.projection
	if len(sp.Permissions) > 0 || len(sp.Questions) > 0 {
		s.core.fireAttention(s, session, AttentionApproval, firstRequestID(sp))
		return
	}
	s.core.clearAttentionKind(s.id, session, AttentionApproval)
}

// firstRequestID names one pending ask, so a click can route to it.
func firstRequestID(sp *SessionProjection) protocol.ID {
	if len(sp.Permissions) > 0 {
		return sp.Permissions[0].ID
	}
	if len(sp.Questions) > 0 {
		return sp.Questions[0].ID
	}
	return ""
}

// wireUsage converts the event's usage record to the wire shape.
func wireUsage(from *protocol.UsageData) protocol.Usage {
	usage := protocol.Usage{
		InputTokens:      from.InputTokens,
		OutputTokens:     from.OutputTokens,
		ReasoningTokens:  from.ReasoningTokens,
		CacheReadTokens:  from.CacheReadTokens,
		CacheWriteTokens: from.CacheWriteTokens,
	}
	if from.TotalTokens != 0 {
		usage.TotalTokens = protocol.NewOptInt64(from.TotalTokens)
	}
	if from.NonCachedInputTokens != 0 {
		usage.NonCachedInputTokens = protocol.NewOptInt64(from.NonCachedInputTokens)
	}
	if from.CostUSD != nil && *from.CostUSD != "" {
		usage.CostUSD = protocol.NewOptString(*from.CostUSD)
	}
	if from.Source != "" {
		usage.Source = protocol.NewOptUsageSource(protocol.UsageSource(from.Source))
	}
	if from.ProviderID != "" {
		usage.ProviderID = protocol.NewOptString(from.ProviderID)
	}
	if from.ModelID != "" {
		usage.ModelID = protocol.NewOptString(from.ModelID)
	}
	if from.Variant != "" {
		usage.Variant = protocol.NewOptString(from.Variant)
	}
	return usage
}

// wireReasoning converts the completed message's reasoning artifacts to the
// wire's display parts. The provider-owned replay artifacts stay durable
// server-side; the client shows the text and how long it took.
func wireReasoning(from []protocol.MessageReasoningData) []protocol.MessageReasoning {
	if len(from) == 0 {
		return nil
	}
	out := make([]protocol.MessageReasoning, 0, len(from))
	for _, part := range from {
		if part.Text == "" {
			continue
		}
		out = append(out, protocol.MessageReasoning{
			Text:       part.Text,
			DurationMs: protocol.NewOptInt64(part.DurationMs),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// wireAttachments converts the event's attachment metadata to the wire shape.
func wireAttachments(from []protocol.MessageAttachmentData) []protocol.Attachment {
	if len(from) == 0 {
		return nil
	}
	out := make([]protocol.Attachment, len(from))
	for i, data := range from {
		out[i] = protocol.Attachment{
			ID:       protocol.ID(data.AttachmentID),
			Filename: data.Filename,
			Mime:     data.MIME,
			Size:     data.Size,
			SHA256:   data.SHA256,
			Kind:     protocol.AttachmentKind(data.Kind),
		}
		if data.Width != 0 {
			out[i].Width = protocol.NewOptInt32(int32(data.Width))
		}
		if data.Height != 0 {
			out[i].Height = protocol.NewOptInt32(int32(data.Height))
		}
	}
	return out
}

// wirePermissionRequest converts the event's pending request to the wire
// shape the UI consumes.
func wirePermissionRequest(from protocol.PermissionRequestData) protocol.PermissionRequest {
	out := protocol.PermissionRequest{
		ID:          protocol.ID(from.ID),
		SessionID:   protocol.ID(from.SessionID),
		WorkspaceID: protocol.ID(from.WorkspaceID),
		ToolCallID:  protocol.ID(from.ToolCallID),
		Tool:        from.Tool,
		Action:      from.Action,
		Resources:   make([]protocol.PermissionResource, len(from.Resources)),
		Required:    from.Required,
		Reason:      protocol.PermissionReason(from.Reason),
		CreatedAt:   from.CreatedAt,
	}
	if from.Message != "" {
		out.Message = protocol.NewOptString(from.Message)
	}
	if len(from.Metadata) > 0 {
		out.Metadata = jx.Raw(from.Metadata)
	}
	for i, resource := range from.Resources {
		out.Resources[i] = protocol.PermissionResource{
			Action:   resource.Action,
			Resource: resource.Resource,
			Effect:   protocol.PermissionEffect(resource.Effect),
			Patterns: resource.Patterns,
		}
	}
	return out
}

// wireQuestion converts the event's pending question to the wire shape.
func wireQuestion(from protocol.QuestionData) protocol.Question {
	out := protocol.Question{
		ID:          protocol.ID(from.ID),
		SessionID:   protocol.ID(from.SessionID),
		WorkspaceID: protocol.ID(from.WorkspaceID),
		CallID:      protocol.ID(from.CallID),
		MessageID:   protocol.ID(from.MessageID),
		Questions:   make([]protocol.QuestionPrompt, len(from.Questions)),
		CreatedAt:   from.CreatedAt,
	}
	for i, prompt := range from.Questions {
		out.Questions[i] = protocol.QuestionPrompt{
			Header:   prompt.Header,
			Question: prompt.Question,
			Options:  make([]protocol.QuestionOption, len(prompt.Options)),
			Multiple: prompt.Multiple,
		}
		for j, option := range prompt.Options {
			out.Questions[i].Options[j] = protocol.QuestionOption{Label: option.Label}
			if option.Description != "" {
				out.Questions[i].Options[j].Description = protocol.NewOptString(option.Description)
			}
		}
	}
	return out
}

// truncateAtBoundary drops the messages and inbox items a recorded historical
// committed revert removed, mirroring the server's own projection. The todo
// list and the active skill keep their current state until the next event or
// sync read corrects them: the client projection does not retain the event
// history a server rebuild would replay.
func truncateAtBoundary(sp *SessionProjection, payload *protocol.SessionRevertCommittedData) {
	if payload.LastMessageID == "" {
		sp.Messages = nil
	} else {
		boundary := -1
		for i, message := range sp.Messages {
			if message.ID == protocol.ID(payload.LastMessageID) {
				boundary = i
				break
			}
		}
		if boundary < 0 {
			// The boundary predates everything the projection kept: every
			// message it holds is after it.
			sp.Messages = nil
		} else {
			sp.Messages = append(sp.Messages[:0], sp.Messages[:boundary+1]...)
		}
	}
	// Inbox items follow their message: an item whose message the historical
	// boundary removed goes with it.
	live := make(map[protocol.ID]struct{}, len(sp.Messages))
	for _, message := range sp.Messages {
		live[message.ID] = struct{}{}
	}
	keptInbox := sp.Inbox[:0]
	for _, item := range sp.Inbox {
		if _, ok := live[item.MessageID]; ok {
			keptInbox = append(keptInbox, item)
		}
	}
	sp.Inbox = keptInbox
}

func upsertCompactionProjection(sp *SessionProjection, record protocol.Compaction) {
	for i, existing := range sp.Compactions {
		if existing.ID == record.ID {
			if !record.Usage.Set && existing.Usage.Set {
				record.Usage = existing.Usage
			}
			sp.Compactions[i] = record
			return
		}
	}
	sp.Compactions = append(sp.Compactions, record)
}

func compactionUsage(u *protocol.UsageData) protocol.Usage {
	out := protocol.Usage{
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		ReasoningTokens: u.ReasoningTokens, CacheReadTokens: u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
	}
	if u.TotalTokens != 0 {
		out.TotalTokens = protocol.NewOptInt64(u.TotalTokens)
	}
	if u.CostUSD != nil {
		out.CostUSD = protocol.NewOptString(*u.CostUSD)
	}
	return out
}
