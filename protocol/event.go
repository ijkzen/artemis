package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Event type names. Session events are durable and recorded in the session's
// event log; control events are stream-local and never replayed.
const (
	// EventSessionCreated is the first durable event of every session. Its
	// payload carries everything the session record is rebuilt from.
	EventSessionCreated = "session.created"
	// EventSessionRenamed records a title change.
	EventSessionRenamed = "session.renamed"
	// EventSessionDeleted is the last durable event of a session. The session
	// and its log are removed in the same transaction that appends it.
	EventSessionDeleted = "session.deleted"
	// EventSessionForked is a historical read-only origin event of a forked
	// session recorded by older builds. Nothing emits it now. Its payload
	// names the session it was copied from.
	EventSessionForked = "session.forked"
	// EventSessionMoved records that a session now works in another directory:
	// a worktree, the workspace root, or an arbitrary canonical directory.
	// Active sessions apply durable move controls at Step boundaries.
	EventSessionMoved = "session.moved"
	// EventWorktreeSessionCreated records that a session was created inside an Artemis-managed Git worktree. Its payload projects a timeline marker only and never creates a message.
	EventWorktreeSessionCreated = "worktree.session.created"
	// EventSessionModelChanged records the session's durable model selection,
	// written as provider/model#variant.
	EventSessionModelChanged = "session.model.changed"
	// EventSessionAgentChanged records the session's durable agent profile.
	// A running execution keeps the profile it pinned at the turn's start;
	// the next turn runs under the new one.
	EventSessionAgentChanged = "session.agent.changed"

	// EventMessageCreated records a user message admitted with a prompt.
	EventMessageCreated = "message.created"
	// EventMessageStarted opens an assistant message at a step boundary. Its
	// text is empty until the message completes.
	EventMessageStarted = "message.started"
	// EventMessageCompleted records an assistant message's final text, whether
	// the model finished, the turn was interrupted, or the stream failed.
	EventMessageCompleted = "message.completed"
	// EventMessageDelta carries streamed assistant text. It is transient and
	// never stored; the completed message carries the full text. Text is a
	// contiguous chunk: the server may merge consecutive provider deltas within
	// a bounded coalesce window (ADR-0035), and concatenating received Text in
	// receive order always yields the exact streamed text before completion.
	EventMessageDelta = "message.delta"
	// EventMessageReasoning carries streamed assistant reasoning. It is
	// transient and never stored; the completed message carries the recorded
	// artifacts. Like message.delta, Text is a contiguous chunk that the server
	// may coalesce within a bounded window; concatenate Text in receive order.
	EventMessageReasoning = "message.reasoning"

	// EventInboxEnqueued admits a prompt into the session's durable inbox.
	EventInboxEnqueued = "inbox.enqueued"
	// EventInboxDelivered marks an item as the turn in progress.
	EventInboxDelivered = "inbox.delivered"
	// EventInboxConsumed marks an item as fully handled.
	EventInboxConsumed = "inbox.consumed"
	// EventInboxReset returns a delivering item to the inbox after an
	// interruption or a crash, so it can be resumed.
	EventInboxReset = "inbox.reset"
	// EventInboxRemoved withdraws a pending item from the inbox. The message
	// it would have delivered leaves the conversation with it.
	EventInboxRemoved = "inbox.removed"
	// EventInboxEdited replaces a pending item's text and attachments in
	// place, at the editor's request.
	EventInboxEdited = "inbox.edited"
	// EventInboxPromoted makes a pending item the next one the session
	// delivers, ahead of the queue.
	EventInboxPromoted = "inbox.promoted"
	// EventInboxReordered applies a new order to the session's pending items.
	EventInboxReordered = "inbox.reordered"
	// EventInboxPaused holds a session's queue: pending items wait until the
	// queue resumes. The reason is `stopped` when the user stopped a response
	// and `error` when a turn failed.
	EventInboxPaused = "inbox.paused"
	// EventInboxResumed releases a session's queue pause.
	EventInboxResumed = "inbox.resumed"
	// EventInboxLocked takes an item's edit lock for one editor. It is
	// transient and memory-only: the lock disappears when the server
	// restarts, and any client may release it.
	EventInboxLocked = "inbox.locked"
	// EventInboxUnlocked releases an item's edit lock. It is transient.
	EventInboxUnlocked = "inbox.unlocked"

	// EventExecutionStarted opens a busy period. At most one execution per
	// session is open at a time.
	EventExecutionStarted = "execution.started"
	// EventExecutionSucceeded closes an execution whose turns finished.
	EventExecutionSucceeded = "execution.succeeded"
	// EventExecutionFailed closes an execution that cannot continue.
	EventExecutionFailed = "execution.failed"
	// EventExecutionInterrupted closes an execution stopped from outside.
	EventExecutionInterrupted = "execution.interrupted"
	// EventStepStarted opens one model request and its tool calls.
	EventStepStarted = "step.started"
	// EventStepEnded closes a step after all its tool calls are terminal.
	EventStepEnded = "step.ended"

	// EventToolCalled records one model-emitted tool call with its final
	// parsed input. It is durable: a call is never lost by a crash.
	EventToolCalled = "session.tool.called"
	// EventToolSuccess is the successful terminal fact of one tool call.
	EventToolSuccess = "session.tool.success"
	// EventToolFailed is the failed terminal fact of one tool call. Every
	// open call gets exactly one terminal fact, whatever ended it.
	EventToolFailed = "session.tool.failed"
	// EventToolProgress reports live progress of a running tool call. It is
	// transient and memory-only: never written to the durable event log,
	// never replayed, and never emitted after the call's terminal fact.
	EventToolProgress = "session.tool.progress"

	// EventQuestionAsked asks the user to answer one or more prompts of a
	// question tool call. It is transient and memory-only.
	EventQuestionAsked = "question.asked"
	// EventQuestionReplied broadcasts the winning answer to every client.
	EventQuestionReplied = "question.replied"
	// EventQuestionCancelled ends a pending question without an answer when
	// the execution is interrupted, the server shuts down, or it times out.
	EventQuestionCancelled = "question.cancelled"

	// EventTodoUpdated records the session's full ordered todo list after a
	// todo tool call. It is durable: the todo projection is rebuilt from it.
	EventTodoUpdated = "session.todo.updated"

	// EventSessionSkillActivated records one durable skill activation. The
	// active-skill projection is rebuilt from it; replaying a historical
	// session.revert.committed event truncates activations after its boundary.
	EventSessionSkillActivated = "session.skill.activated"

	// EventSessionCompactionStarted opens a durable running compaction row at
	// the moment its history snapshot is chosen. Its event sequence is start_seq;
	// the covered message boundary through_seq bounds structured tail replay.
	EventSessionCompactionStarted = "session.compaction.started"
	// EventSessionCompacted completes a running compaction (or, in historical
	// logs, records a completed compaction directly) for later model requests.
	EventSessionCompacted = "session.compacted"
	// EventSessionCompactionFailed settles a running compaction as failed with
	// its error and accumulated summary-call usage.
	EventSessionCompactionFailed = "session.compaction.failed"
	// EventSessionCompacting reports a compaction currently in progress. It is
	// transient and live-only: the durable session.compacted event records the
	// outcome, and Active=false clears the status after a failure or cancel.
	EventSessionCompacting = "session.compacting"
	// EventSessionRetry reports that a model request scheduled a transient
	// retry after a retryable stream/provider failure. It is live-only: it is
	// never persisted to the event log and never appears in transcript replay.
	EventSessionRetry = "session.retry"

	// EventSessionRevertCommitted is a historical durable event from the removed
	// revert capability. Its projection still truncates messages, inbox items,
	// todos, and active skills when an older log is replayed, imported, or forked;
	// the current Runtime never emits it.
	EventSessionRevertCommitted = "session.revert.committed"
	// EventSessionRevertCleared is a historical durable event from the removed
	// revert capability. Its projection drops legacy revert_json on replay only;
	// the current Runtime never emits it.
	EventSessionRevertCleared = "session.revert.cleared"

	// EventPermissionAsked asks one or more clients to decide a tool call's
	// pending resources. It is transient and memory-only.
	EventPermissionAsked = "permission.asked"
	// EventPermissionReplied broadcasts the winning reply to every client.
	EventPermissionReplied = "permission.replied"
	// EventPermissionCancelled ends a pending request without a reply when
	// the execution is interrupted, the server shuts down, or a policy
	// forbids it.
	EventPermissionCancelled = "permission.cancelled"

	// EventServerRestarted is a control event published on the volatile global
	// feed after crash recovery. It is never stored.
	EventServerRestarted = "server.restarted"
	// EventLogSynced is a control event carrying the sequence a log replay is
	// complete to. It is written to one stream and never stored.
	EventLogSynced = "log.synced"
	// EventJobUpdated reports a background job's start or terminal state. It
	// is transient: jobs are memory-only.
	EventJobUpdated = "session.job.updated"

	// EventSessionUnreadChanged reports a session's unread marker. It is
	// transient: unread is organizational state outside the event log, and
	// every client refreshes it from the session listing at the next sync.
	EventSessionUnreadChanged = "session.unread.changed"

	// EventWorkspaceCreated, EventWorkspaceUpdated, and EventWorkspaceDeleted
	// publish administrative workspace changes on the volatile global feed.
	EventWorkspaceCreated = "workspace.created"
	EventWorkspaceUpdated = "workspace.updated"
	EventWorkspaceDeleted = "workspace.deleted"

	// EventConfigUpdated reports that a configuration revision changed. It is
	// transient: clients re-read GET /config rather than projecting it from
	// the event.
	EventConfigUpdated = "config.updated"

	// EventMCPStatus reports one MCP server's connection state. It is
	// transient: the client re-reads GET /workspaces/{id}/mcp rather than
	// projecting it.
	EventMCPStatus = "mcp.status"
	// EventWorktreeCreationUpdated is a transient server-scoped event carrying the latest state of an in-flight or failed worktree creation.
	EventWorktreeCreationUpdated = "worktree.creation.updated"
	// EventMCPToolsChanged reports that one MCP server's tool set changed. It
	// is transient and names the added, removed, and changed tools.
	EventMCPToolsChanged = "mcp.tools_changed"
	// EventMCPResourcesChanged reports that one MCP server's resource list
	// changed. It is transient.
	EventMCPResourcesChanged = "mcp.resources_changed"

	// EventDevicesChanged reports that the paired-device list changed: a
	// claim (direct or relay), rename, self-reported metadata update, revoke,
	// or delete. It is transient: clients re-read GET /devices.
	EventDevicesChanged = "devices.changed"
	// EventCredentialsChanged reports that a credential entry was stored or
	// deleted. It is transient and never carries a secret value: clients
	// re-read the affected listing.
	EventCredentialsChanged = "credentials.changed"
	// EventAutomationsChanged reports that scheduled tasks or their run
	// history changed. It is transient: clients re-read the task list (and
	// open run history).
	EventAutomationsChanged = "automations.changed"
	// EventKanbanChanged reports a committed kanban board or card mutation
	// for one project. It is transient: clients re-read the affected board
	// list/detail through KanbanStamp + FetchGate.
	EventKanbanChanged = "kanban.changed"
)

// EventVersion1 is the first shape version of every event type in protocol
// v1. A version is never reused for a different shape: a payload that changes
// meaning gets a new version, and the old one keeps decoding.
const EventVersion1 int64 = 1

// EventData is the decoded payload of a known event type.
type EventData interface {
	eventData()
}

// SessionCreatedData is the payload of session.created. ParentID, Depth, and
// AgentID are additive optional fields: a root session leaves ParentID empty
// and a reader that predates subagents sees the old shape.
type SessionCreatedData struct {
	WorkspaceID string `json:"workspaceID"`
	Directory   string `json:"directory"`
	// WorktreeRoot is the managed worktree checkout root when this session starts directly inside one. Empty for ordinary sessions.
	WorktreeRoot string `json:"worktreeRoot,omitempty"`
	Title        string `json:"title"`
	// ParentID names the session that spawned this child session. Empty for a
	// root session.
	ParentID string `json:"parentID,omitempty"`
	// Depth is the child's distance from the root: a root session is 0 and a
	// child of a root session is 1.
	Depth int64 `json:"depth,omitempty"`
	// AgentID is the agent profile the session runs.
	AgentID string `json:"agentID,omitempty"`
}

// SessionRenamedData is the payload of session.renamed.
type SessionRenamedData struct {
	Title string `json:"title"`
}

// SessionDeletedData is the payload of session.deleted.
type SessionDeletedData struct{}

// SessionForkedData is the payload of session.forked, the first event of a
// forked session. The fork is a root session: it carries no parent and its
// history is independent of the session it was copied from. ForkedFromSessionID
// names that source session; the source may be deleted without affecting the
// fork.
type SessionForkedData struct {
	WorkspaceID string `json:"workspaceID"`
	Directory   string `json:"directory"`
	Title       string `json:"title"`
	// AgentID is the agent profile the forked session runs.
	AgentID string `json:"agentID,omitempty"`
	// ForkedFromSessionID names the session this one was copied from.
	ForkedFromSessionID string `json:"forkedFromSessionID"`
}

// SessionMovedData is the payload of session.moved. Directory is the
// canonical absolute session directory after the move; the worktree row it
// belongs to is administrative state, not durable history.
type SessionMovedData struct {
	Directory string `json:"directory"`
}

// SessionModelChangedData is the payload of session.model.changed. Model is
// the exact provider/model#variant selection.
type SessionModelChangedData struct {
	Model string `json:"model"`
	// Override marks a subagent-level selection that outranks the agent
	// profile, unlike a normal session selection.
	Override bool `json:"override,omitempty"`
}

// SessionAgentChangedData is the payload of session.agent.changed. Agent is
// the profile ID; empty resets the session to the server's default profile.
type SessionAgentChangedData struct {
	Agent string `json:"agent"`
}

// MessageAttachmentData is one attachment referenced by a user message. It
// carries metadata only: the bytes live in the blob store and are addressed
// by their digest.
type MessageAttachmentData struct {
	AttachmentID string `json:"attachmentID"`
	Filename     string `json:"filename"`
	MIME         string `json:"mime"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
	Kind         string `json:"kind"`
	Width        int    `json:"width,omitempty"`
	Height       int    `json:"height,omitempty"`
}

// MessageNoticeRestart marks the server-authored restart continuation prompt
// injected when an execution claim is resumed after a server restart.
const MessageNoticeRestart = "restart"

const (
	// MessageNoticeSynthetic marks a server-authored synthetic guidance message
	// (such as the prompt injected after blocking work is moved to background or
	// instructions discovered lazily by read).
	MessageNoticeSynthetic = "synthetic"
	// MessageNoticeLocation marks a server-authored location notice added when
	// a durable session move control changes the session directory.
	MessageNoticeLocation = "location"
	// MessageNoticeJobNotification marks a background shell job completion note
	// delivered to the model as a user message. Clients hide it from user bubbles,
	// update the originating bash tool card, and render a subtle result row.
	MessageNoticeJobNotification = "job_notification"
	// MessageNoticeInterrupt marks the hidden model-only user-stop marker
	// (`[Request interrupted by user]` or `... for tool use`, ZCode
	// `interrupt_marker`). It persists in the message log so provider requests
	// replay it, but clients never render it as a user bubble or a turn of its own.
	MessageNoticeInterrupt = "interrupt"
	// MessageNoticeSubagentNotification marks a background subagent completion
	// note delivered to the model as a user message. Clients never render it
	// as a user bubble or expose the <subagent> body in the main transcript.
	MessageNoticeSubagentNotification = "subagent_notification"
)

// BackgroundJobNoticeMetadata is the JSON payload of a shell job notification
// message's Metadata. Status uses state.BackgroundStatus values ("completed",
// "error", "cancelled").
type BackgroundJobNoticeMetadata struct {
	JobID      string `json:"jobID"`
	ToolCallID string `json:"toolCallID,omitempty"`
	Status     string `json:"status"`
}

// SubagentNoticeMetadata is the JSON payload of a subagent notification
// message's Metadata. SessionID is the child session ID and Status uses
// state.BackgroundStatus values ("completed", "error", "cancelled").
type SubagentNoticeMetadata struct {
	SessionID string `json:"sessionID"`
	Status    string `json:"status"`
}

// MessageCreatedData is the payload of message.created. Attachments,
// Description, and Metadata are additive optional fields: a reader that
// predates one ignores it, and a message without them encodes as before.
type MessageCreatedData struct {
	MessageID   string                  `json:"messageID"`
	Role        MessageRole             `json:"role"`
	Text        string                  `json:"text"`
	Attachments []MessageAttachmentData `json:"attachments,omitempty"`
	// Source is the command whose expansion became the prompt, empty for
	// an ordinary one: the transcript's authority for the message's
	// command badge.
	Source string `json:"source,omitempty"`
	// Notice marks a server-authored notice message ("restart" is the
	// recovery continuation prompt, "synthetic" is synthetic guidance,
	// "location" is a directory-move notice, and "job_notification" or
	// "subagent_notification" are background completion notes) rather than
	// a prompt a person typed. It is additive; Source stays empty so clients
	// never render a command badge for it.
	Notice string `json:"notice,omitempty"`
	// Description is a short human-facing summary of a synthetic message,
	// such as "Loaded packages/api/AGENTS.md" for lazy instructions.
	Description string `json:"description,omitempty"`
	// Metadata is opaque message metadata. Lazy instruction synthetics record
	// {"instruction":{"paths":[...]}} with the injected absolute file paths.
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

// MessageStartedData is the payload of message.started.
type MessageStartedData struct {
	MessageID string `json:"messageID"`
	Step      int64  `json:"step"`
}

// UsageData is the normalized token counts a provider reported for one
// message. It is present only when the provider reported usage.
type UsageData struct {
	InputTokens          int64 `json:"inputTokens"`
	OutputTokens         int64 `json:"outputTokens"`
	ReasoningTokens      int64 `json:"reasoningTokens"`
	CacheReadTokens      int64 `json:"cacheReadTokens"`
	CacheWriteTokens     int64 `json:"cacheWriteTokens"`
	TotalTokens          int64 `json:"totalTokens,omitempty"`
	NonCachedInputTokens int64 `json:"nonCachedInputTokens,omitempty"`
	// CostUSD is an advisory catalog-priced cost as a decimal string. It is
	// absent when the price is unknown and is never a billing figure.
	CostUSD *string `json:"costUSD,omitempty"`
	// Source is "provider" when counts were reported, or "unavailable" when
	// the provider sent none. Counts are never estimated.
	Source     string `json:"source,omitempty"`
	ProviderID string `json:"providerID,omitempty"`
	ModelID    string `json:"modelID,omitempty"`
	Variant    string `json:"variant,omitempty"`
}

// ProviderMetaData is opaque provider-owned replay data attached to a
// reasoning artifact or tool call. Clients preserve and round-trip it but never
// interpret it.
type ProviderMetaData struct {
	ProviderID       string `json:"providerID,omitempty"`
	ModelID          string `json:"modelID,omitempty"`
	Protocol         string `json:"protocol,omitempty"`
	Signature        string `json:"signature,omitempty"`
	RedactedData     string `json:"redactedData,omitempty"`
	ItemID           string `json:"itemID,omitempty"`
	EncryptedContent string `json:"encryptedContent,omitempty"`
}

// MessageReasoningData is one provider reasoning artifact of an assistant
// message. It is durable so a later request can replay it for the same
// provider and model. DurationMs is display data: how long the artifact's text
// took to arrive, in milliseconds, absent when no timing was recorded.
type MessageReasoningData struct {
	Text       string            `json:"text,omitempty"`
	DurationMs int64             `json:"durationMs,omitempty"`
	Meta       *ProviderMetaData `json:"providerMeta,omitempty"`
}

// MessageCompletedData is the payload of message.completed. Reasoning is an
// additive optional field: a reader that predates it ignores it, and a message
// without reasoning encodes as before.
type MessageCompletedData struct {
	MessageID string                 `json:"messageID"`
	Text      string                 `json:"text"`
	Usage     *UsageData             `json:"usage,omitempty"`
	Reasoning []MessageReasoningData `json:"reasoning,omitempty"`
}

// MessageDeltaData is the payload of the transient message.delta event. Text is
// one contiguous streamed text chunk (possibly coalesced from adjacent deltas
// within the server's coalesce window); append Text in receive order.
type MessageDeltaData struct {
	MessageID string `json:"messageID"`
	Text      string `json:"text"`
}

// MessageReasoningDeltaData is the payload of the transient message.reasoning
// event; Text may merge adjacent reasoning deltas within the coalesce window.
type MessageReasoningDeltaData struct {
	MessageID string `json:"messageID"`
	Text      string `json:"text"`
}

// InboxEnqueuedData is the payload of inbox.enqueued. SourceType and SourceID
// are additive optional fields: a user prompt leaves them empty, a background
// job completion sets {"job", job_…}, a background subagent result sets
// {"subagent", ses_…}, and a prompt the server expanded from a command
// template sets {"command", <command ID>}.
type InboxEnqueuedData struct {
	ItemID     string        `json:"itemID"`
	MessageID  string        `json:"messageID"`
	Delivery   InboxDelivery `json:"delivery"`
	SourceType string        `json:"sourceType,omitempty"`
	SourceID   string        `json:"sourceID,omitempty"`
}

// InboxDeliveredData is the payload of inbox.delivered. ExecutionID is the
// ID of the execution.started event that opened the turn's execution.
// ConfigRevision is the config revision pinned for this turn.
type InboxDeliveredData struct {
	ItemID         string `json:"itemID"`
	ExecutionID    string `json:"executionID"`
	ConfigRevision string `json:"configRevision,omitempty"`
	// Model is the exact selection resolved for this turn's first step.
	Model string `json:"model,omitempty"`
}

// InboxConsumedData is the payload of inbox.consumed.
type InboxConsumedData struct {
	ItemID string `json:"itemID"`
}

// InboxResetData is the payload of inbox.reset.
type InboxResetData struct {
	ItemID string `json:"itemID"`
}

// InboxRemovedData is the payload of inbox.removed. MessageID names the user
// message the item would have delivered; the projection drops both rows.
type InboxRemovedData struct {
	ItemID    string `json:"itemID"`
	MessageID string `json:"messageID"`
}

// InboxEditedData is the payload of inbox.edited. Attachments is an additive
// optional field: an edit without attachments leaves the message's as they
// were.
type InboxEditedData struct {
	ItemID      string                  `json:"itemID"`
	MessageID   string                  `json:"messageID"`
	Text        string                  `json:"text"`
	Attachments []MessageAttachmentData `json:"attachments,omitempty"`
}

// InboxPromotedData is the payload of inbox.promoted.
type InboxPromotedData struct {
	ItemID string `json:"itemID"`
}

// InboxReorderedData is the payload of inbox.reordered. Items name the
// session's pending items in their new order; unnamed items keep their
// relative order behind them.
type InboxReorderedData struct {
	Items []string `json:"items"`
}

// InboxPauseReason says why a session's queue is holding its pending items.
type InboxPauseReason string

const (
	// InboxPauseStopped is a pause the user's stop of a response recorded.
	InboxPauseStopped InboxPauseReason = "stopped"
	// InboxPauseError is a pause a failed turn recorded.
	InboxPauseError InboxPauseReason = "error"
	// InboxPauseManual is a pause set without a stop or a failure.
	InboxPauseManual InboxPauseReason = "manual"
)

// InboxPausedData is the payload of inbox.paused.
type InboxPausedData struct {
	Reason InboxPauseReason `json:"reason,omitempty"`
}

// InboxResumedData is the payload of inbox.resumed.
type InboxResumedData struct{}

// InboxLockedData is the payload of the transient inbox.locked event.
type InboxLockedData struct {
	ItemID string `json:"itemID"`
	Editor string `json:"editor"`
}

// InboxUnlockedData is the payload of the transient inbox.unlocked event.
type InboxUnlockedData struct {
	ItemID string `json:"itemID"`
}

// ExecutionStartedData is the payload of execution.started. ConfigRevision is
// the config revision pinned when the execution opened.
type ExecutionStartedData struct {
	Model          string `json:"model"`
	ConfigRevision string `json:"configRevision,omitempty"`
}

// ExecutionSucceededData is the payload of execution.succeeded.
type ExecutionSucceededData struct{}

// ExecutionFailedData is the payload of execution.failed.
type ExecutionFailedData struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ExecutionInterruptedData is the payload of execution.interrupted.
type ExecutionInterruptedData struct {
	Reason InterruptReason `json:"reason"`
}

// SnapshotFileData is one file a snapshot changed relative to the previous
// step boundary. Status is added, modified, or deleted.
type SnapshotFileData struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// StepStartedData is the payload of step.started. SnapshotID and
// SnapshotTreeID are additive optional fields: a snapshot is captured before
// the model request when the session directory is a Git work tree. Snapshots
// are directory-scoped; a child session in the same directory shares them.
type StepStartedData struct {
	Step      int64  `json:"step"`
	MessageID string `json:"messageID"`
	// SnapshotID is the opaque ID of the step-start snapshot.
	SnapshotID string `json:"snapshotID,omitempty"`
	// SnapshotTreeID names the snapshot's Git tree in the snapshot object
	// database. Clients never interpret it.
	SnapshotTreeID string `json:"snapshotTreeID,omitempty"`
}

// StepEndedData is the payload of step.ended. SnapshotID and SnapshotFiles are
// additive optional fields: the end snapshot is captured once every tool call
// is terminal, on success and on failure.
type StepEndedData struct {
	Step int64 `json:"step"`
	// SnapshotID is the opaque ID of the step-end snapshot.
	SnapshotID string `json:"snapshotID,omitempty"`
	// SnapshotTreeID names the snapshot's Git tree.
	SnapshotTreeID string `json:"snapshotTreeID,omitempty"`
	// SnapshotFiles are the files the step changed relative to its start.
	SnapshotFiles []SnapshotFileData `json:"snapshotFiles,omitempty"`
}

// SessionRevertCommittedData is the historical payload of
// session.revert.committed, decoded only for compatibility replay. The
// boundary keeps every message up to and including LastMessageID. LastMessageID
// is empty when the boundary precedes every message. BoundaryEventSeq names the
// step event whose snapshot is the boundary; projections use it to restore the
// todo list that existed then.
type SessionRevertCommittedData struct {
	SnapshotID       string `json:"snapshotID"`
	Step             int64  `json:"step"`
	BoundaryEventSeq int64  `json:"boundaryEventSeq"`
	LastMessageID    string `json:"lastMessageID,omitempty"`
	LastMessageMs    int64  `json:"lastMessageMs,omitempty"`
}

// SessionRevertClearedData is the historical payload of
// session.revert.cleared, decoded only for compatibility replay.
type SessionRevertClearedData struct {
	SnapshotID string `json:"snapshotID"`
}

// ToolContentPart is one part of a tool result content array. A text part
// carries Text; a file part names an attachment and repeats its display
// metadata so a reader that has only the log can render it.
type ToolContentPart struct {
	Type         string `json:"type"`
	Text         string `json:"text,omitempty"`
	AttachmentID string `json:"attachmentID,omitempty"`
	MIME         string `json:"mime,omitempty"`
	Name         string `json:"name,omitempty"`
}

// ToolErrorData is the typed failure of a tool call.
type ToolErrorData struct {
	Type     string          `json:"type"`
	Message  string          `json:"message"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

// ToolUserStoppedMetadataKey marks a tool failure closed on a user-stop
// boundary: model requests substitute ZCode's fixed stopped-tool instruction
// and projections show the card as `stopped` without changing Error.Message.
const ToolUserStoppedMetadataKey = "userStopped"

// ToolStoppedByCancel reports whether a failed tool call reads as stopped
// (cancelled) rather than failed: clean `aborted` cancellations, plus terminals
// closed at a user-stop boundary (`userStopped` metadata, including
// `outcome_unknown` closes when the run itself was stopped).
func ToolStoppedByCancel(errType string, metadata json.RawMessage) bool {
	if errType == "aborted" {
		return true
	}
	return ToolUserStoppedFlag(metadata)
}

// ToolUserStoppedFlag reports whether error metadata carries userStopped: true.
func ToolUserStoppedFlag(metadata json.RawMessage) bool {
	if len(metadata) == 0 {
		return false
	}
	var meta struct {
		UserStopped bool `json:"userStopped"`
	}
	return json.Unmarshal(metadata, &meta) == nil && meta.UserStopped
}

// ToolCalledData is the payload of session.tool.called. Input is the final
// parsed model input, kept as raw JSON so a client can render it verbatim.
type ToolCalledData struct {
	ToolCallID     string            `json:"toolCallID"`
	Tool           string            `json:"tool"`
	Title          string            `json:"title,omitempty"`
	Input          json.RawMessage   `json:"input"`
	MessageID      string            `json:"messageID"`
	ProviderCallID string            `json:"providerCallID,omitempty"`
	ProviderMeta   *ProviderMetaData `json:"providerMeta,omitempty"`
}

// ToolSuccessData is the payload of session.tool.success.
type ToolSuccessData struct {
	ToolCallID string            `json:"toolCallID"`
	Tool       string            `json:"tool"`
	Content    []ToolContentPart `json:"content"`
	Metadata   json.RawMessage   `json:"metadata,omitempty"`
	DurationMs int64             `json:"durationMs"`
}

// ToolProgressData is the payload of the transient session.tool.progress
// event. Phase is "output" for streamed text Delta or "status" for structured
// Metadata (such as shell shellID/status or subagent sessionID/status).
type ToolProgressData struct {
	ToolCallID string          `json:"toolCallID"`
	Tool       string          `json:"tool"`
	MessageID  string          `json:"messageID,omitempty"`
	Phase      string          `json:"phase"`
	Delta      string          `json:"delta,omitempty"`
	Metadata   json.RawMessage `json:"metadata,omitempty"`
}

// ToolFailedData is the payload of session.tool.failed. Content carries the
// model-facing failure text when there is one.
type ToolFailedData struct {
	ToolCallID string            `json:"toolCallID"`
	Tool       string            `json:"tool"`
	Error      ToolErrorData     `json:"error"`
	Content    []ToolContentPart `json:"content,omitempty"`
	DurationMs int64             `json:"durationMs"`
}

// QuestionOptionData is one selectable option of a question prompt.
type QuestionOptionData struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// QuestionPromptData is one prompt of a question tool call. A free-text answer
// is always available; Options may be empty.
type QuestionPromptData struct {
	Header   string               `json:"header"`
	Question string               `json:"question"`
	Options  []QuestionOptionData `json:"options,omitempty"`
	Multiple bool                 `json:"multiple,omitempty"`
}

// QuestionData is one pending question request. It is memory-only; the normal
// tool call and its result are the only durable trace.
type QuestionData struct {
	ID          string               `json:"id"`
	SessionID   string               `json:"sessionID"`
	WorkspaceID string               `json:"workspaceID"`
	CallID      string               `json:"callID"`
	MessageID   string               `json:"messageID"`
	Questions   []QuestionPromptData `json:"questions"`
	CreatedAt   int64                `json:"createdAt"`
}

// QuestionAskedData is the payload of the transient question.asked event.
type QuestionAskedData struct {
	Question QuestionData `json:"question"`
}

// QuestionRepliedData is the payload of the transient question.replied event.
// Answers are index-aligned with the questions; an empty array marks an
// unanswered question. The first valid reply wins and every client receives
// this fact.
type QuestionRepliedData struct {
	QuestionID string     `json:"questionID"`
	SessionID  string     `json:"sessionID"`
	Answers    [][]string `json:"answers"`
	Dismissed  bool       `json:"dismissed"`
	Message    string     `json:"message,omitempty"`
	Actor      string     `json:"actor"`
	ClientID   string     `json:"clientID,omitempty"`
	At         int64      `json:"at"`
}

// QuestionCancelledData is the payload of the transient
// question.cancelled event.
type QuestionCancelledData struct {
	QuestionID string `json:"questionID"`
	SessionID  string `json:"sessionID"`
	Reason     string `json:"reason"`
	At         int64  `json:"at"`
}

// TodoItemData is one item of the session todo list. Position is the item's
// index in the ordered list the event carries.
type TodoItemData struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Status  string `json:"status"`
}

// TodoUpdatedData is the payload of session.todo.updated. It carries the full
// ordered list, so a projection replaces the session's rows with it.
type TodoUpdatedData struct {
	Todos []TodoItemData `json:"todos"`
}

// SessionSkillActivatedData is the payload of session.skill.activated.
// SkillID names the activated skill. The skill tool injects the body, base
// directory, and supporting paths as its result; the event only records the
// durable activation.
type SessionSkillActivatedData struct {
	SkillID string `json:"skillID"`
}

// SessionCompactionStartedData is the payload of session.compaction.started.
// Recent is the serialized verbatim context selected by splitConversation;
// it is saved in the checkpoint and not replayed as structured messages.
type SessionCompactionStartedData struct {
	CompactionID               string            `json:"compactionID"`
	Agent                      string            `json:"agent"`
	Trigger                    CompactionTrigger `json:"trigger"`
	Summary                    string            `json:"summary,omitempty"`
	Recent                     string            `json:"recent,omitempty"`
	Model                      string            `json:"model,omitempty"`
	InputID                    string            `json:"inputID,omitempty"`
	FirstKeptMessageID         string            `json:"firstKeptMessageID,omitempty"`
	SummarizedThroughMessageID string            `json:"summarizedThroughMessageID,omitempty"`
	BeforeTokens               int64             `json:"beforeTokens"`
	ThroughSeq                 int64             `json:"throughSeq,omitempty"`
}

// SessionCompactedData is the payload of session.compacted. New text
// compactions complete a checkpoint in place; historical events with no Mode
// default to structured rows on replay and are adapted when read.
type SessionCompactedData struct {
	CompactionID string `json:"compactionID"`
	// Agent names the hidden profile that generated the summary.
	Agent string `json:"agent"`
	// Trigger is what caused the compaction.
	Trigger CompactionTrigger `json:"trigger"`
	// Summary is the Markdown checkpoint summary.
	Summary string `json:"summary"`
	// Recent is the serialized recent context stored beside the summary.
	Recent string `json:"recent,omitempty"`
	// Model is the provider/model reference that produced the summary.
	Model string `json:"model,omitempty"`
	// Mode is "checkpoint" for new rows and "structured" for legacy rows.
	Mode string `json:"mode,omitempty"`
	// InputID names the durable manual control when the trigger is manual.
	InputID string `json:"inputID,omitempty"`
	// Usage is the total usage across all summary calls of this compaction.
	Usage *UsageData `json:"usage,omitempty"`
	// FirstKeptMessageID anchors the legacy kept window (or the first recent
	// entry); SummarizedThroughMessageID is the last summarized message.
	FirstKeptMessageID         string `json:"firstKeptMessageID,omitempty"`
	SummarizedThroughMessageID string `json:"summarizedThroughMessageID,omitempty"`
	// BeforeTokens and AfterTokens are the estimated context sizes before and
	// after compaction. They are estimates, never billed usage.
	BeforeTokens int64 `json:"beforeTokens"`
	AfterTokens  int64 `json:"afterTokens"`
}

// SessionCompactionFailedData is the payload of session.compaction.failed.
type SessionCompactionFailedData struct {
	CompactionID               string            `json:"compactionID"`
	Agent                      string            `json:"agent"`
	Trigger                    CompactionTrigger `json:"trigger"`
	InputID                    string            `json:"inputID,omitempty"`
	Model                      string            `json:"model,omitempty"`
	ErrorCode                  string            `json:"errorCode"`
	ErrorMessage               string            `json:"errorMessage"`
	Usage                      *UsageData        `json:"usage,omitempty"`
	FirstKeptMessageID         string            `json:"firstKeptMessageID,omitempty"`
	SummarizedThroughMessageID string            `json:"summarizedThroughMessageID,omitempty"`
	BeforeTokens               int64             `json:"beforeTokens,omitempty"`
	AfterTokens                int64             `json:"afterTokens,omitempty"`
}

// SessionCompactingData is the payload of the transient session.compacting
// event. Active true marks a compaction running; false clears it when the
// summary finishes, fails, or is cancelled. Trigger names what caused it.
type SessionCompactingData struct {
	Active  bool              `json:"active"`
	Trigger CompactionTrigger `json:"trigger,omitempty"`
}

// SessionRetryData is the payload of the transient session.retry event.
// Attempt is the 1-based retry number about to run; MaxAttempts is the retry
// budget; DelayMs is the scheduled backoff before the retry; Code is the
// classified provider failure code (empty for an inactivity stall).
type SessionRetryData struct {
	Attempt     int    `json:"attempt"`
	MaxAttempts int    `json:"maxAttempts"`
	DelayMs     int64  `json:"delayMs"`
	Code        string `json:"code"`
}

// PermissionResourceData is one resource a pending permission request asks
// about.
type PermissionResourceData struct {
	Action   string   `json:"action"`
	Resource string   `json:"resource"`
	Effect   string   `json:"effect"`
	Patterns []string `json:"patterns,omitempty"`
}

// PermissionRequestData is one pending permission request.
type PermissionRequestData struct {
	ID          string                   `json:"id"`
	SessionID   string                   `json:"sessionID"`
	WorkspaceID string                   `json:"workspaceID"`
	ToolCallID  string                   `json:"toolCallID"`
	Tool        string                   `json:"tool"`
	Action      string                   `json:"action"`
	Resources   []PermissionResourceData `json:"resources"`
	Required    bool                     `json:"required"`
	Reason      string                   `json:"reason"`
	Message     string                   `json:"message,omitempty"`
	Metadata    json.RawMessage          `json:"metadata,omitempty"`
	CreatedAt   int64                    `json:"createdAt"`
}

// PermissionAskedData is the payload of the transient permission.asked event.
type PermissionAskedData struct {
	Request PermissionRequestData `json:"request"`
}

// PermissionRepliedData is the payload of the transient permission.replied
// event. The first valid reply wins; every client receives this fact.
type PermissionRepliedData struct {
	RequestID  string   `json:"requestID"`
	SessionID  string   `json:"sessionID"`
	Decision   string   `json:"decision"`
	Message    string   `json:"message,omitempty"`
	Actor      string   `json:"actor"`
	ClientID   string   `json:"clientID,omitempty"`
	At         int64    `json:"at"`
	SavedRules []string `json:"savedRules,omitempty"`
	Batch      bool     `json:"batch,omitempty"`
}

// PermissionCancelledData is the payload of the transient
// permission.cancelled event.
type PermissionCancelledData struct {
	RequestID string `json:"requestID"`
	SessionID string `json:"sessionID"`
	Reason    string `json:"reason"`
	At        int64  `json:"at"`
}

// ServerRestartedData is the payload of server.restarted.
type ServerRestartedData struct{}

// LogSyncedData is the payload of log.synced.
type LogSyncedData struct {
	Watermark int64 `json:"watermark"`
}

// ConfigDiagnosticData is one configuration diagnostic carried on
// config.updated. It never contains a secret value.
type ConfigDiagnosticData struct {
	Severity string `json:"severity"`
	Code     string `json:"code"`
	Path     string `json:"path,omitempty"`
	Source   string `json:"source,omitempty"`
	Message  string `json:"message"`
}

// WorkspaceCreatedData carries one newly registered workspace.
type WorkspaceCreatedData struct {
	Workspace Workspace `json:"workspace"`
}

// WorkspaceUpdatedData carries the complete updated workspace.
type WorkspaceUpdatedData struct {
	Workspace Workspace `json:"workspace"`
}

// WorkspaceDeletedData names the workspace removed from the registry.
type WorkspaceDeletedData struct {
	WorkspaceID string `json:"workspaceID"`
}

// ConfigUpdatedData is the payload of the transient config.updated event. The
// revision is what the next turn pins; WorkspaceID is empty for a global
// change.
type ConfigUpdatedData struct {
	Revision    string                 `json:"revision"`
	Scope       string                 `json:"scope"`
	WorkspaceID string                 `json:"workspaceID,omitempty"`
	Diagnostics []ConfigDiagnosticData `json:"diagnostics,omitempty"`
}

// WorktreeSessionCreatedData is the payload of the durable
// worktree.session.created marker. Output is bounded to its trailing 32 KiB.
// It projects into session_worktree_markers only, never into messages.
type WorktreeSessionCreatedData struct {
	WorktreePath string `json:"worktreePath"`
	SHA          string `json:"sha"`
	Ref          string `json:"ref,omitempty"`
	Output       string `json:"output,omitempty"`
	CopiedFiles  int64  `json:"copiedFiles"`
}

// WorktreeCreationUpdatedData is the payload of the transient server-scoped
// worktree.creation.updated event. Removed marks a record that settled and
// was dropped from the active creation registry.
type WorktreeCreationUpdatedData struct {
	Creation WorktreeCreation `json:"creation"`
}

// MarshalJSON encodes Creation through its ogen pointer MarshalJSON so unset
// optional fields are omitted rather than emitted as null, which ogen's
// UnmarshalJSON rejects on decode.
func (d WorktreeCreationUpdatedData) MarshalJSON() ([]byte, error) {
	c := d.Creation
	inner, err := json.Marshal(&c)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(inner)+16)
	out = append(out, `{"creation":`...)
	out = append(out, inner...)
	out = append(out, '}')
	return out, nil
}

// MCPStatusData is the payload of the transient mcp.status event. It carries
// no credential, header, or environment value.
type MCPStatusData struct {
	Server          string `json:"server"`
	WorkspaceID     string `json:"workspaceID"`
	State           string `json:"state"`
	Error           string `json:"error,omitempty"`
	ToolCount       int64  `json:"toolCount"`
	ProtocolVersion string `json:"protocolVersion,omitempty"`
}

// MCPToolsChangedData is the payload of the transient mcp.tools_changed event.
type MCPToolsChangedData struct {
	Server  string   `json:"server"`
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
	Changed []string `json:"changed,omitempty"`
}

// MCPResourcesChangedData is the payload of the transient mcp.resources_changed
// event.
type MCPResourcesChangedData struct {
	Server string `json:"server"`
}

// JobUpdatedData is the payload of the transient session.job.updated event.
// Output is not carried: clients read the job's bounded ring through the job
// endpoint.
type JobUpdatedData struct {
	JobID     string `json:"jobID"`
	SessionID string `json:"sessionID"`
	Status    string `json:"status"`
	Command   string `json:"command"`
	ExitCode  *int   `json:"exitCode,omitempty"`
	Signal    string `json:"signal,omitempty"`
	StartedAt int64  `json:"startedAt"`
	EndedAt   int64  `json:"endedAt,omitempty"`
}

// DevicesChangedData is the payload of the transient devices.changed event.
// DeviceID is the device that changed when known, for diagnostics only;
// clients always refetch the whole list so ordering and fields stay coherent.
type DevicesChangedData struct {
	DeviceID string `json:"deviceID,omitempty"`
}

// CredentialsChangedData is the payload of the transient
// credentials.changed event. It names only the key scope and ID, never a
// credential value.
type CredentialsChangedData struct {
	Scope string `json:"scope,omitempty"`
	ID    string `json:"id,omitempty"`
}

// AutomationsChangedData is the payload of the transient
// automations.changed event. Clients re-read the task list and any open run
// history rather than merging per-row deltas.
type AutomationsChangedData struct{}

// KanbanChangedData is the payload of the transient kanban.changed event.
// BoardID names the board touched (or deleted) when known; the envelope
// carries WorkspaceID. Clients refetch lists/details rather than merging
// per-card deltas from the event body.
type KanbanChangedData struct {
	BoardID string `json:"boardID,omitempty"`
}

// SessionUnreadChangedData is the payload of the transient
// session.unread.changed event. Zero means the session was read; any other
// value is the marker that made it unread. The envelope carries the session
// and workspace IDs.
type SessionUnreadChangedData struct {
	UnreadAt int64 `json:"unreadAt"`
}

func (*SessionCreatedData) eventData()           {}
func (*SessionForkedData) eventData()            {}
func (*SessionMovedData) eventData()             {}
func (*SessionModelChangedData) eventData()      {}
func (*SessionAgentChangedData) eventData()      {}
func (*SessionRenamedData) eventData()           {}
func (*SessionDeletedData) eventData()           {}
func (*MessageCreatedData) eventData()           {}
func (*MessageStartedData) eventData()           {}
func (*MessageCompletedData) eventData()         {}
func (*MessageDeltaData) eventData()             {}
func (*MessageReasoningDeltaData) eventData()    {}
func (*InboxEnqueuedData) eventData()            {}
func (*InboxDeliveredData) eventData()           {}
func (*InboxConsumedData) eventData()            {}
func (*InboxResetData) eventData()               {}
func (*InboxRemovedData) eventData()             {}
func (*InboxEditedData) eventData()              {}
func (*InboxPromotedData) eventData()            {}
func (*InboxReorderedData) eventData()           {}
func (*InboxPausedData) eventData()              {}
func (*InboxResumedData) eventData()             {}
func (*InboxLockedData) eventData()              {}
func (*InboxUnlockedData) eventData()            {}
func (*ExecutionStartedData) eventData()         {}
func (*ExecutionSucceededData) eventData()       {}
func (*ExecutionFailedData) eventData()          {}
func (*ExecutionInterruptedData) eventData()     {}
func (*StepStartedData) eventData()              {}
func (*StepEndedData) eventData()                {}
func (*ToolCalledData) eventData()               {}
func (*ToolSuccessData) eventData()              {}
func (*ToolFailedData) eventData()               {}
func (*ToolProgressData) eventData()             {}
func (*QuestionAskedData) eventData()            {}
func (*QuestionRepliedData) eventData()          {}
func (*QuestionCancelledData) eventData()        {}
func (*TodoUpdatedData) eventData()              {}
func (*SessionSkillActivatedData) eventData()    {}
func (*SessionCompactionStartedData) eventData() {}
func (*SessionCompactedData) eventData()         {}
func (*SessionCompactionFailedData) eventData()  {}
func (*SessionCompactingData) eventData()        {}
func (*SessionRetryData) eventData()             {}
func (*SessionUnreadChangedData) eventData()     {}
func (*SessionRevertCommittedData) eventData()   {}
func (*SessionRevertClearedData) eventData()     {}
func (*PermissionAskedData) eventData()          {}
func (*PermissionRepliedData) eventData()        {}
func (*PermissionCancelledData) eventData()      {}
func (*ServerRestartedData) eventData()          {}
func (*LogSyncedData) eventData()                {}
func (*JobUpdatedData) eventData()               {}
func (*MCPStatusData) eventData()                {}
func (*WorktreeSessionCreatedData) eventData()   {}
func (*WorktreeCreationUpdatedData) eventData()  {}
func (*MCPToolsChangedData) eventData()          {}
func (*MCPResourcesChangedData) eventData()      {}
func (*ConfigUpdatedData) eventData()            {}
func (*WorkspaceCreatedData) eventData()         {}
func (*WorkspaceUpdatedData) eventData()         {}
func (*WorkspaceDeletedData) eventData()         {}
func (*DevicesChangedData) eventData()           {}
func (*CredentialsChangedData) eventData()       {}
func (*AutomationsChangedData) eventData()       {}
func (*KanbanChangedData) eventData()            {}

var (
	// ErrUnknownEventType reports an event type this decoder does not know.
	// Clients ignore event types they do not understand.
	ErrUnknownEventType = errors.New("protocol: unknown event type")
	// ErrUnknownEventVersion reports a known event type at a version this
	// decoder does not understand. The payload cannot be interpreted safely.
	ErrUnknownEventVersion = errors.New("protocol: unknown event version")
)

// latestVersions maps each known event type to the newest version this
// decoder understands. Every version from EventVersion1 up to it is known.
var latestVersions = map[string]int64{
	EventSessionCreated:           EventVersion1,
	EventSessionForked:            EventVersion1,
	EventSessionMoved:             EventVersion1,
	EventWorktreeSessionCreated:   EventVersion1,
	EventSessionModelChanged:      EventVersion1,
	EventSessionAgentChanged:      EventVersion1,
	EventSessionRenamed:           EventVersion1,
	EventSessionDeleted:           EventVersion1,
	EventMessageCreated:           EventVersion1,
	EventMessageStarted:           EventVersion1,
	EventMessageCompleted:         EventVersion1,
	EventMessageDelta:             EventVersion1,
	EventMessageReasoning:         EventVersion1,
	EventInboxEnqueued:            EventVersion1,
	EventInboxDelivered:           EventVersion1,
	EventInboxConsumed:            EventVersion1,
	EventInboxReset:               EventVersion1,
	EventInboxRemoved:             EventVersion1,
	EventInboxEdited:              EventVersion1,
	EventInboxPromoted:            EventVersion1,
	EventInboxReordered:           EventVersion1,
	EventInboxPaused:              EventVersion1,
	EventInboxResumed:             EventVersion1,
	EventInboxLocked:              EventVersion1,
	EventInboxUnlocked:            EventVersion1,
	EventExecutionStarted:         EventVersion1,
	EventExecutionSucceeded:       EventVersion1,
	EventExecutionFailed:          EventVersion1,
	EventExecutionInterrupted:     EventVersion1,
	EventStepStarted:              EventVersion1,
	EventStepEnded:                EventVersion1,
	EventToolCalled:               EventVersion1,
	EventToolSuccess:              EventVersion1,
	EventToolFailed:               EventVersion1,
	EventToolProgress:             EventVersion1,
	EventQuestionAsked:            EventVersion1,
	EventQuestionReplied:          EventVersion1,
	EventQuestionCancelled:        EventVersion1,
	EventTodoUpdated:              EventVersion1,
	EventSessionSkillActivated:    EventVersion1,
	EventSessionCompactionStarted: EventVersion1,
	EventSessionCompacted:         EventVersion1,
	EventSessionCompactionFailed:  EventVersion1,
	EventSessionCompacting:        EventVersion1,
	EventSessionRetry:             EventVersion1,
	EventSessionRevertCommitted:   EventVersion1,
	EventSessionRevertCleared:     EventVersion1,
	EventPermissionAsked:          EventVersion1,
	EventPermissionReplied:        EventVersion1,
	EventPermissionCancelled:      EventVersion1,
	EventServerRestarted:          EventVersion1,
	EventLogSynced:                EventVersion1,
	EventJobUpdated:               EventVersion1,
	EventSessionUnreadChanged:     EventVersion1,
	EventConfigUpdated:            EventVersion1,
	EventMCPStatus:                EventVersion1,
	EventWorktreeCreationUpdated:  EventVersion1,
	EventMCPToolsChanged:          EventVersion1,
	EventMCPResourcesChanged:      EventVersion1,
	EventWorkspaceCreated:         EventVersion1,
	EventWorkspaceUpdated:         EventVersion1,
	EventWorkspaceDeleted:         EventVersion1,
	EventDevicesChanged:           EventVersion1,
	EventCredentialsChanged:       EventVersion1,
	EventAutomationsChanged:       EventVersion1,
	EventKanbanChanged:            EventVersion1,
}

// UnknownEventVersion reports whether eventType is known but version is not.
// An unknown event type is not an unknown version: callers skip event types
// they do not know, but a known type at an unknown version makes the session
// state unsafe to project.
func UnknownEventVersion(eventType string, version int64) bool {
	latest, known := latestVersions[eventType]
	return known && (version < EventVersion1 || version > latest)
}

// DecodeEventData decodes the payload of a known event. Unknown fields are
// ignored. It returns an error wrapping ErrUnknownEventType for a type it does
// not know and ErrUnknownEventVersion for a known type at an unknown version.
func DecodeEventData(eventType string, version int64, data []byte) (EventData, error) {
	if UnknownEventVersion(eventType, version) {
		return nil, fmt.Errorf("%w: %s version %d", ErrUnknownEventVersion, eventType, version)
	}
	var target EventData
	switch eventType {
	case EventSessionCreated:
		target = &SessionCreatedData{}
	case EventSessionForked:
		target = &SessionForkedData{}
	case EventSessionMoved:
		target = &SessionMovedData{}
	case EventWorktreeSessionCreated:
		target = &WorktreeSessionCreatedData{}
	case EventSessionModelChanged:
		target = &SessionModelChangedData{}
	case EventSessionAgentChanged:
		target = &SessionAgentChangedData{}
	case EventSessionRenamed:
		target = &SessionRenamedData{}
	case EventSessionDeleted:
		target = &SessionDeletedData{}
	case EventMessageCreated:
		target = &MessageCreatedData{}
	case EventMessageStarted:
		target = &MessageStartedData{}
	case EventMessageCompleted:
		target = &MessageCompletedData{}
	case EventMessageDelta:
		target = &MessageDeltaData{}
	case EventMessageReasoning:
		target = &MessageReasoningDeltaData{}
	case EventInboxEnqueued:
		target = &InboxEnqueuedData{}
	case EventInboxDelivered:
		target = &InboxDeliveredData{}
	case EventInboxConsumed:
		target = &InboxConsumedData{}
	case EventInboxReset:
		target = &InboxResetData{}
	case EventInboxRemoved:
		target = &InboxRemovedData{}
	case EventInboxEdited:
		target = &InboxEditedData{}
	case EventInboxPromoted:
		target = &InboxPromotedData{}
	case EventInboxReordered:
		target = &InboxReorderedData{}
	case EventInboxPaused:
		target = &InboxPausedData{}
	case EventInboxResumed:
		target = &InboxResumedData{}
	case EventInboxLocked:
		target = &InboxLockedData{}
	case EventInboxUnlocked:
		target = &InboxUnlockedData{}
	case EventExecutionStarted:
		target = &ExecutionStartedData{}
	case EventExecutionSucceeded:
		target = &ExecutionSucceededData{}
	case EventExecutionFailed:
		target = &ExecutionFailedData{}
	case EventExecutionInterrupted:
		target = &ExecutionInterruptedData{}
	case EventStepStarted:
		target = &StepStartedData{}
	case EventStepEnded:
		target = &StepEndedData{}
	case EventToolCalled:
		target = &ToolCalledData{}
	case EventToolSuccess:
		target = &ToolSuccessData{}
	case EventToolFailed:
		target = &ToolFailedData{}
	case EventToolProgress:
		target = &ToolProgressData{}
	case EventQuestionAsked:
		target = &QuestionAskedData{}
	case EventQuestionReplied:
		target = &QuestionRepliedData{}
	case EventQuestionCancelled:
		target = &QuestionCancelledData{}
	case EventTodoUpdated:
		target = &TodoUpdatedData{}
	case EventSessionSkillActivated:
		target = &SessionSkillActivatedData{}
	case EventSessionCompactionStarted:
		target = &SessionCompactionStartedData{}
	case EventSessionCompacted:
		target = &SessionCompactedData{}
	case EventSessionCompactionFailed:
		target = &SessionCompactionFailedData{}
	case EventSessionCompacting:
		target = &SessionCompactingData{}
	case EventSessionRetry:
		target = &SessionRetryData{}
	case EventSessionRevertCommitted:
		target = &SessionRevertCommittedData{}
	case EventSessionRevertCleared:
		target = &SessionRevertClearedData{}
	case EventPermissionAsked:
		target = &PermissionAskedData{}
	case EventPermissionReplied:
		target = &PermissionRepliedData{}
	case EventPermissionCancelled:
		target = &PermissionCancelledData{}
	case EventServerRestarted:
		target = &ServerRestartedData{}
	case EventLogSynced:
		target = &LogSyncedData{}
	case EventJobUpdated:
		target = &JobUpdatedData{}
	case EventSessionUnreadChanged:
		target = &SessionUnreadChangedData{}
	case EventConfigUpdated:
		target = &ConfigUpdatedData{}
	case EventMCPStatus:
		target = &MCPStatusData{}
	case EventWorktreeCreationUpdated:
		target = &WorktreeCreationUpdatedData{}
	case EventMCPToolsChanged:
		target = &MCPToolsChangedData{}
	case EventMCPResourcesChanged:
		target = &MCPResourcesChangedData{}
	case EventWorkspaceCreated:
		target = &WorkspaceCreatedData{}
	case EventWorkspaceUpdated:
		target = &WorkspaceUpdatedData{}
	case EventWorkspaceDeleted:
		target = &WorkspaceDeletedData{}
	case EventDevicesChanged:
		target = &DevicesChangedData{}
	case EventCredentialsChanged:
		target = &CredentialsChangedData{}
	case EventAutomationsChanged:
		target = &AutomationsChangedData{}
	case EventKanbanChanged:
		target = &KanbanChangedData{}
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnknownEventType, eventType)
	}
	if err := json.Unmarshal(data, target); err != nil {
		return nil, fmt.Errorf("protocol: decode %s payload: %w", eventType, err)
	}
	return target, nil
}
