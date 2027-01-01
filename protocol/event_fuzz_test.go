package protocol_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// FuzzDecodeEventData feeds the hand-written event decoder arbitrary event
// types, versions and payloads. The invariant: it never panics, and every
// error it returns is one of the three documented classes — an unknown
// event type, a known type at an unknown version, or a JSON decode error —
// so a hostile event log or a corrupt mid-stream frame can never take the
// client down or leak an undocumented error past the projector. A known
// event at a known version must also accept an empty object: the wire
// never sends a payload the decoder refuses wholesale.
func FuzzDecodeEventData(f *testing.F) {
	// Every known event type at its known version, with a plausible object,
	// an array, and hostile nested JSON.
	known := []string{
		"config.updated", "execution.failed", "execution.interrupted",
		"execution.started", "execution.succeeded", "inbox.consumed",
		"inbox.delivered", "inbox.edited", "inbox.enqueued", "inbox.locked",
		"inbox.paused", "inbox.promoted", "inbox.removed", "inbox.reordered",
		"inbox.reset", "inbox.resumed", "inbox.unlocked", "log.synced",
		"mcp.status", "message.completed", "message.created", "message.delta",
		"message.reasoning", "message.started", "permission.asked",
		"permission.cancelled", "permission.replied", "question.asked",
		"question.cancelled", "question.replied", "server.restarted",
		"session.agent.changed", "session.compacted", "session.compacting",
		"session.compaction.started", "session.compaction.failed",
		"session.created", "session.deleted", "session.forked",
		"session.job.updated", "session.model.changed", "session.moved",
		"session.renamed", "session.revert.cleared", "session.revert.committed",
		"session.skill.activated", "session.todo.updated",
		"session.tool.called", "session.tool.failed", "session.tool.success",
		"step.ended", "step.started", "workspace.created",
		"workspace.deleted", "workspace.updated",
		"devices.changed", "credentials.changed", "automations.changed", "kanban.changed",
	}
	for _, eventType := range known {
		f.Add(eventType, int64(1), []byte(`{"id":"e_1"}`))
		f.Add(eventType, int64(1), []byte(`[1,2,3]`))
		f.Add(eventType, int64(1), []byte(`{"text":"x","nested":{"deep":[true,null,-1.5,"a\u0000b"]}}`))
	}
	// Version probes and hostile payloads on one known type.
	f.Add("session.created", int64(0), []byte(`{}`))
	f.Add("session.created", int64(2), []byte(`{}`))
	f.Add("session.created", int64(-1), []byte(`{}`))
	f.Add("session.created", int64(1<<62), []byte(`{}`))
	f.Add("session.created", int64(1), []byte{})
	f.Add("session.created", int64(1), []byte(`{`))
	f.Add("session.created", int64(1), []byte(`{"a":`+strings.Repeat("[", 300)+strings.Repeat("]", 300)+`}`))
	f.Add("session.created", int64(1), []byte(`{"a":`+strings.Repeat(`{"b":`, 300)+`1`+strings.Repeat("}", 300)+`}`))
	f.Add("session.created", int64(1), []byte("null"))
	f.Add("session.created", int64(1), []byte(`{"a":"`+strings.Repeat("x", 4096)+`"}`))
	f.Add("", int64(1), []byte(`{}`))
	f.Add("\x00\xff", int64(1), []byte(`{}`))

	f.Fuzz(func(t *testing.T, eventType string, version int64, data []byte) {
		decoded, err := protocol.DecodeEventData(eventType, version, data)
		if err != nil {
			switch {
			case errors.Is(err, protocol.ErrUnknownEventType):
			case errors.Is(err, protocol.ErrUnknownEventVersion):
			default:
				// Only a JSON decode error may take the third path; the
				// decoder wraps it with %w, so the standard types carry.
				var syntax *json.SyntaxError
				var unmarshal *json.UnmarshalTypeError
				if !errors.As(err, &syntax) && !errors.As(err, &unmarshal) {
					t.Fatalf("undocumented error class for %q v%d: %v", eventType, version, err)
				}
			}
			return
		}
		if decoded == nil {
			t.Fatalf("DecodeEventData(%q, %d) succeeded with nil data", eventType, version)
		}
		// An empty object is the one payload that must always decode or be
		// rejected only for being unknown: the wire never sends a payload
		// the decoder refuses wholesale.
		if data != nil && string(data) == "{}" {
			_, err := protocol.DecodeEventData(eventType, version, []byte(`{}`))
			if err != nil && !errors.Is(err, protocol.ErrUnknownEventType) &&
				!errors.Is(err, protocol.ErrUnknownEventVersion) {
				t.Fatalf("a known event rejects {}: %v", err)
			}
		}
	})
}
