package clientcore

import "github.com/ijkzen/artemis/protocol"

// AutomationSourcePrefix marks a user message source that names a scheduled
// automation run rather than a slash command.
const AutomationSourcePrefix = protocol.AutomationMessageSourcePrefix

// SessionProjection is the client-side, memory-only projection of one
// focused session, rebuilt from sync reads and reduced from events. It is
// never a source of truth: a fresh sync read replaces it wholesale. The
// server is the only source of truth.
//
// Pending permission and question asks are part of the projection. They
// leave pending only through a decision reply the caller passed explicitly
// or through the server's own resolution (a replied or cancelled event, a
// 404, or a policy denial): there is no dismiss path and no auto-approve
// path.
type SessionProjection struct {
	Session   protocol.Session
	Watermark int64
	// Messages are the newest messages, bounded by the message limits.
	Messages []protocol.Message
	Inbox    []protocol.InboxItem
	// Execution is the newest execution, nil while none has run.
	Execution *protocol.ExecutionState
	// TurnTimings holds the durable per-turn start/end and status facts keyed
	// by the turn's user prompt message ID.
	TurnTimings map[string]protocol.TurnTiming
	// Streaming is the assistant message whose text is still arriving.
	Streaming *protocol.ActiveMessage
	// Questions and Permissions are the pending asks, in creation order.
	Questions   []protocol.Question
	Permissions []protocol.PermissionRequest
	Todos       []protocol.TodoItem
	// Activity is the composer's activity batch: background jobs and direct
	// subagent child sessions, running and ended. It is memory-only client
	// projection state seeded from sync reads and reduced from events.
	Activity    SessionActivity
	Compactions []protocol.Compaction
	// WorktreeMarkers are persistent worktree-creation timeline markers from durable events, never messages.
	WorktreeMarkers []protocol.WorktreeMarker
	// Compacting is the compaction currently running for this session, from
	// the transient session.compacting event; nil when none is running.
	Compacting *ActiveCompaction
	// Skill is the newest activated skill ID.
	Skill string
	// CommandSources names the command each user message was admitted
	// from, keyed by the message ID. The server expands a `/command`
	// prompt before admitting it, so the stored text carries no `/cmd`
	// token; the durable inbox.enqueued event that carried the source is
	// the transcript's authority for the message's command badge. The
	// map outlives the inbox items, which leave the projection once
	// consumed.
	CommandSources map[protocol.ID]string
	// Stale reports that a durable event this build cannot interpret
	// arrived. The projection's content is no longer trustworthy; the UI
	// must say so instead of rendering it.
	Stale bool
	// PendingMessages and PendingInbox name the optimistic overlay entries
	// a prompt send inserted and a response has not reconciled yet.
	PendingMessages map[protocol.ID]struct{}
	PendingInbox    map[protocol.ID]struct{}
	// InboxPreviews holds a pending queue item's display payload, keyed by
	// the item's ID. The queue panel renders it even when the item's message
	// has left the bounded message list; the item's delivery, removal, or
	// consumption drops it.
	InboxPreviews map[protocol.ID]InboxPreview
	// ReplyingRequests names the asks whose reply is in flight, so the UI
	// disables the sheet's actions while the double-submit lock holds.
	ReplyingRequests map[protocol.ID]struct{}
	// AlwaysUnavailable names the permission requests whose Always option
	// is disabled: a required ask, or one the server refused Always for.
	AlwaysUnavailable map[protocol.ID]struct{}
	// Resolved names the asks a resolution event ended while this client
	// only watched them — a reply from another client, or a cancellation —
	// so the sheet that was showing the ask can say who handled it. A reply
	// this client itself posted never records here: its own result carries
	// the winner. Memory-only like the asks it follows.
	Resolved map[protocol.ID]ResolvedAsk
}

// ActiveCompaction is one compaction currently in progress.
type ActiveCompaction struct {
	Trigger protocol.CompactionTrigger
	Started int64
}

// InboxPreview is a pending queue item's display payload: its prompt text and
// the attachments it carries.
type InboxPreview struct {
	Text        string
	Attachments []protocol.Attachment
}

// ResolvedAsk is what a resolution event said about one pending ask this
// client was only watching. A reply carries its decision or the winning
// answer; a cancellation carries its reason.
type ResolvedAsk struct {
	// Decision is a permission reply's `once`, `always`, or `reject`, empty
	// for a question.
	Decision string
	// Answered is a question reply's winning answer, empty when the reply
	// was a skip or a permission reply.
	Answered string
	// Dismissed marks an explicitly skipped question.
	Dismissed bool
	// Cancelled marks an ask the server ended without a reply.
	Cancelled bool
	// Reason is a cancellation's reason.
	Reason string
	// Actor names the principal that replied.
	Actor string
	// ClientID names the answering client, when the reply carried one.
	ClientID string
}

// stashPreview records one pending queue item's display payload.
func (p *SessionProjection) stashPreview(itemID protocol.ID, text string, attachments []protocol.Attachment) {
	if p.InboxPreviews == nil {
		p.InboxPreviews = map[protocol.ID]InboxPreview{}
	}
	p.InboxPreviews[itemID] = InboxPreview{
		Text:        text,
		Attachments: append([]protocol.Attachment(nil), attachments...),
	}
}

// QueuedInbox returns the pending queue item the message ID admitted. A
// prompt still waiting in the queue shows in the composer's queue panel
// instead of the conversation; it appears in the transcript only once it
// delivers.
func (p *SessionProjection) QueuedInbox(id protocol.ID) (protocol.InboxItem, bool) {
	for _, item := range p.Inbox {
		if item.ID == id && item.State == protocol.InboxStatePending &&
			item.Delivery == protocol.InboxDeliveryQueue {
			return item, true
		}
	}
	return protocol.InboxItem{}, false
}

// FirstUserText is the text of the earliest user message the projection
// holds, empty when it holds none. A session row falls back to its excerpt
// while the generated title has not arrived.
func (p *SessionProjection) FirstUserText() string {
	for _, message := range p.Messages {
		if message.Role == protocol.MessageRoleUser && message.Text != "" && message.Notice.Or("") == "" {
			return message.Text
		}
	}
	return ""
}

// ExecutionFailure is one failed execution's durable facts: the reason a
// shell explains above the composer instead of leaving an empty reply.
type ExecutionFailure struct {
	// ExecutionID identifies the execution; a dismissal is keyed by it.
	ExecutionID string
	// Code is the typed failure code, empty when the server sent none.
	Code string
	// Message is the server's redacted explanation, possibly empty.
	Message string
	// Started and Ended are Unix milliseconds; Ended is 0 when the server
	// recorded no end.
	Started int64
	Ended   int64
}

// LastFailure returns the newest execution's failure. It reports false while
// an execution runs, after a success or an interruption, and before any run:
// only a failed terminal fact is a reason to explain.
func (p *SessionProjection) LastFailure() (ExecutionFailure, bool) {
	if p.Execution == nil || p.Execution.Status != protocol.ExecutionStatusFailed {
		return ExecutionFailure{}, false
	}
	return ExecutionFailure{
		ExecutionID: string(p.Execution.ID),
		Code:        p.Execution.Code.Or(""),
		Message:     p.Execution.Message.Or(""),
		Started:     p.Execution.Started,
		Ended:       p.Execution.Ended.Or(0),
	}, true
}

// copyProjection deep-copies a projection so a reader never aliases the
// owner's slices.
func copyProjection(in *SessionProjection) SessionProjection {
	out := *in
	out.Messages = append([]protocol.Message(nil), in.Messages...)
	out.Inbox = append([]protocol.InboxItem(nil), in.Inbox...)
	out.Questions = append([]protocol.Question(nil), in.Questions...)
	out.Permissions = append([]protocol.PermissionRequest(nil), in.Permissions...)
	out.Todos = append([]protocol.TodoItem(nil), in.Todos...)
	out.Activity.Jobs = append([]ActivityJob(nil), in.Activity.Jobs...)
	out.Activity.Subagents = append([]ActivitySubagent(nil), in.Activity.Subagents...)
	out.Compactions = append([]protocol.Compaction(nil), in.Compactions...)
	out.WorktreeMarkers = append([]protocol.WorktreeMarker(nil), in.WorktreeMarkers...)
	if in.TurnTimings != nil {
		out.TurnTimings = make(map[string]protocol.TurnTiming, len(in.TurnTimings))
		for id, timing := range in.TurnTimings {
			out.TurnTimings[id] = timing
		}
	}
	if in.Execution != nil {
		execution := *in.Execution
		out.Execution = &execution
	}
	if in.Streaming != nil {
		streaming := *in.Streaming
		out.Streaming = &streaming
	}
	if in.Compacting != nil {
		compacting := *in.Compacting
		out.Compacting = &compacting
	}
	if in.PendingMessages != nil {
		out.PendingMessages = make(map[protocol.ID]struct{}, len(in.PendingMessages))
		for id := range in.PendingMessages {
			out.PendingMessages[id] = struct{}{}
		}
	}
	if in.PendingInbox != nil {
		out.PendingInbox = make(map[protocol.ID]struct{}, len(in.PendingInbox))
		for id := range in.PendingInbox {
			out.PendingInbox[id] = struct{}{}
		}
	}
	if in.InboxPreviews != nil {
		out.InboxPreviews = make(map[protocol.ID]InboxPreview, len(in.InboxPreviews))
		for id, preview := range in.InboxPreviews {
			preview.Attachments = append([]protocol.Attachment(nil), preview.Attachments...)
			out.InboxPreviews[id] = preview
		}
	}
	if in.ReplyingRequests != nil {
		out.ReplyingRequests = make(map[protocol.ID]struct{}, len(in.ReplyingRequests))
		for id := range in.ReplyingRequests {
			out.ReplyingRequests[id] = struct{}{}
		}
	}
	if in.AlwaysUnavailable != nil {
		out.AlwaysUnavailable = make(map[protocol.ID]struct{}, len(in.AlwaysUnavailable))
		for id := range in.AlwaysUnavailable {
			out.AlwaysUnavailable[id] = struct{}{}
		}
	}
	if in.Resolved != nil {
		out.Resolved = make(map[protocol.ID]ResolvedAsk, len(in.Resolved))
		for id, resolved := range in.Resolved {
			out.Resolved[id] = resolved
		}
	}
	return out
}

// messageBytes approximates a message's retained size: its text, its
// reasoning and tool-call parts, its attachments' metadata, and a constant
// for the metadata around them. An attachment weighs only the metadata the
// client keeps — the bytes stay server-side, so their declared size would
// evict messages a phone (1 MiB budget) can display.
func messageBytes(message protocol.Message) int64 {
	size := int64(len(message.Text)) + 128
	for _, part := range message.Reasoning {
		size += int64(len(part.Text)) + 16
	}
	for _, call := range message.ToolCalls {
		size += int64(len(call.ToolCallID)+len(call.Tool)) + 48
		for _, raw := range call.Input.Value {
			size += int64(len(raw))
		}
		for _, part := range call.Content {
			size += int64(len(part.Text.Or("")) + 24)
		}
	}
	for _, attachment := range message.Attachments {
		size += int64(len(attachment.ID)+len(attachment.Filename)+
			len(attachment.Mime)+len(attachment.SHA256)+len(attachment.Kind)) + 64
	}
	return size
}

// trimMessages drops the oldest messages while the projection exceeds the
// documented count and byte bounds.
func trimMessages(messages []protocol.Message, limits Limits) []protocol.Message {
	total := int64(0)
	for _, message := range messages {
		total += messageBytes(message)
	}
	for len(messages) > 0 &&
		(len(messages) > limits.MessagesPerSession || total > limits.MessageBytesPerSession) {
		total -= messageBytes(messages[0])
		messages = messages[1:]
	}
	return messages
}
