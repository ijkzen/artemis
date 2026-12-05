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

	// EventMessageCreated records a user message admitted with a prompt.
	EventMessageCreated = "message.created"
	// EventMessageStarted opens an assistant message at a step boundary. Its
	// text is empty until the message completes.
	EventMessageStarted = "message.started"
	// EventMessageCompleted records an assistant message's final text, whether
	// the model finished, the turn was interrupted, or the stream failed.
	EventMessageCompleted = "message.completed"
	// EventMessageDelta carries streamed assistant text. It is transient and
	// never stored; the completed message carries the full text.
	EventMessageDelta = "message.delta"

	// EventInboxEnqueued admits a prompt into the session's durable inbox.
	EventInboxEnqueued = "inbox.enqueued"
	// EventInboxDelivered marks an item as the turn in progress.
	EventInboxDelivered = "inbox.delivered"
	// EventInboxConsumed marks an item as fully handled.
	EventInboxConsumed = "inbox.consumed"
	// EventInboxReset returns a delivering item to the inbox after an
	// interruption or a crash, so it can be resumed.
	EventInboxReset = "inbox.reset"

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

	// EventServerRestarted is a control event published on the volatile global
	// feed after crash recovery. It is never stored.
	EventServerRestarted = "server.restarted"
	// EventLogSynced is a control event carrying the sequence a log replay is
	// complete to. It is written to one stream and never stored.
	EventLogSynced = "log.synced"
)

// EventVersion1 is the first shape version of every event type in protocol
// v1. A version is never reused for a different shape: a payload that changes
// meaning gets a new version, and the old one keeps decoding.
const EventVersion1 int64 = 1

// EventData is the decoded payload of a known event type.
type EventData interface {
	eventData()
}

// SessionCreatedData is the payload of session.created.
type SessionCreatedData struct {
	WorkspaceID string `json:"workspaceID"`
	Directory   string `json:"directory"`
	Title       string `json:"title"`
}

// SessionRenamedData is the payload of session.renamed.
type SessionRenamedData struct {
	Title string `json:"title"`
}

// SessionDeletedData is the payload of session.deleted.
type SessionDeletedData struct{}

// MessageCreatedData is the payload of message.created.
type MessageCreatedData struct {
	MessageID string      `json:"messageID"`
	Role      MessageRole `json:"role"`
	Text      string      `json:"text"`
}

// MessageStartedData is the payload of message.started.
type MessageStartedData struct {
	MessageID string `json:"messageID"`
	Step      int64  `json:"step"`
}

// UsageData is the normalized token counts a provider reported for one
// message. It is present only when the provider reported usage.
type UsageData struct {
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	ReasoningTokens  int64 `json:"reasoningTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
}

// MessageCompletedData is the payload of message.completed.
type MessageCompletedData struct {
	MessageID string     `json:"messageID"`
	Text      string     `json:"text"`
	Usage     *UsageData `json:"usage,omitempty"`
}

// MessageDeltaData is the payload of the transient message.delta event.
type MessageDeltaData struct {
	MessageID string `json:"messageID"`
	Text      string `json:"text"`
}

// InboxEnqueuedData is the payload of inbox.enqueued.
type InboxEnqueuedData struct {
	ItemID    string        `json:"itemID"`
	MessageID string        `json:"messageID"`
	Delivery  InboxDelivery `json:"delivery"`
}

// InboxDeliveredData is the payload of inbox.delivered. ExecutionID is the
// ID of the execution.started event that opened the turn's execution.
type InboxDeliveredData struct {
	ItemID      string `json:"itemID"`
	ExecutionID string `json:"executionID"`
}

// InboxConsumedData is the payload of inbox.consumed.
type InboxConsumedData struct {
	ItemID string `json:"itemID"`
}

// InboxResetData is the payload of inbox.reset.
type InboxResetData struct {
	ItemID string `json:"itemID"`
}

// ExecutionStartedData is the payload of execution.started.
type ExecutionStartedData struct {
	Model string `json:"model"`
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

// StepStartedData is the payload of step.started.
type StepStartedData struct {
	Step      int64  `json:"step"`
	MessageID string `json:"messageID"`
}

// StepEndedData is the payload of step.ended.
type StepEndedData struct {
	Step int64 `json:"step"`
}

// ServerRestartedData is the payload of server.restarted.
type ServerRestartedData struct{}

// LogSyncedData is the payload of log.synced.
type LogSyncedData struct {
	Watermark int64 `json:"watermark"`
}

func (*SessionCreatedData) eventData()       {}
func (*SessionRenamedData) eventData()       {}
func (*SessionDeletedData) eventData()       {}
func (*MessageCreatedData) eventData()       {}
func (*MessageStartedData) eventData()       {}
func (*MessageCompletedData) eventData()     {}
func (*MessageDeltaData) eventData()         {}
func (*InboxEnqueuedData) eventData()        {}
func (*InboxDeliveredData) eventData()       {}
func (*InboxConsumedData) eventData()        {}
func (*InboxResetData) eventData()           {}
func (*ExecutionStartedData) eventData()     {}
func (*ExecutionSucceededData) eventData()   {}
func (*ExecutionFailedData) eventData()      {}
func (*ExecutionInterruptedData) eventData() {}
func (*StepStartedData) eventData()          {}
func (*StepEndedData) eventData()            {}
func (*ServerRestartedData) eventData()      {}
func (*LogSyncedData) eventData()            {}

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
	EventSessionCreated:       EventVersion1,
	EventSessionRenamed:       EventVersion1,
	EventSessionDeleted:       EventVersion1,
	EventMessageCreated:       EventVersion1,
	EventMessageStarted:       EventVersion1,
	EventMessageCompleted:     EventVersion1,
	EventMessageDelta:         EventVersion1,
	EventInboxEnqueued:        EventVersion1,
	EventInboxDelivered:       EventVersion1,
	EventInboxConsumed:        EventVersion1,
	EventInboxReset:           EventVersion1,
	EventExecutionStarted:     EventVersion1,
	EventExecutionSucceeded:   EventVersion1,
	EventExecutionFailed:      EventVersion1,
	EventExecutionInterrupted: EventVersion1,
	EventStepStarted:          EventVersion1,
	EventStepEnded:            EventVersion1,
	EventServerRestarted:      EventVersion1,
	EventLogSynced:            EventVersion1,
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
	case EventInboxEnqueued:
		target = &InboxEnqueuedData{}
	case EventInboxDelivered:
		target = &InboxDeliveredData{}
	case EventInboxConsumed:
		target = &InboxConsumedData{}
	case EventInboxReset:
		target = &InboxResetData{}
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
	case EventServerRestarted:
		target = &ServerRestartedData{}
	case EventLogSynced:
		target = &LogSyncedData{}
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnknownEventType, eventType)
	}
	if err := json.Unmarshal(data, target); err != nil {
		return nil, fmt.Errorf("protocol: decode %s payload: %w", eventType, err)
	}
	return target, nil
}
