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

// LogSyncedData is the payload of log.synced.
type LogSyncedData struct {
	Watermark int64 `json:"watermark"`
}

func (*SessionCreatedData) eventData() {}
func (*SessionRenamedData) eventData() {}
func (*SessionDeletedData) eventData() {}
func (*LogSyncedData) eventData()      {}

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
	EventSessionCreated: EventVersion1,
	EventSessionRenamed: EventVersion1,
	EventSessionDeleted: EventVersion1,
	EventLogSynced:      EventVersion1,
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
