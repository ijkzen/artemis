package clientcore_test

import (
	"encoding/json"
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

func findCallByID(sp *clientcore.SessionProjection, callID string) *protocol.ToolCall {
	for i := range sp.Messages {
		for j := range sp.Messages[i].ToolCalls {
			if sp.Messages[i].ToolCalls[j].ToolCallID == callID {
				return &sp.Messages[i].ToolCalls[j]
			}
		}
	}
	return nil
}

// Invariant: transient session.tool.progress updates only running tool parts,
// merges metadata and appends text deltas once per envelope ID across both
// streams, leaves settled calls untouched on late progress, and never comes
// from durable replay.
func TestCoreReducesToolProgressOntoRunningCallsOnly(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventMessageStarted,
		protocol.MessageStartedData{MessageID: testMessage, Step: 1}, protocol.ID(testSession), 1, protocol.EventVersion1))
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventToolCalled,
		protocol.ToolCalledData{ToolCallID: "call_shell", Tool: "shell",
			Input: json.RawMessage(`{"command":"echo hi"}`), MessageID: testMessage},
		protocol.ID(testSession), 2, protocol.EventVersion1))
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventToolCalled,
		protocol.ToolCalledData{ToolCallID: "call_sub", Tool: "subagent",
			Input: json.RawMessage(`{"prompt":"go"}`), MessageID: testMessage},
		protocol.ID(testSession), 3, protocol.EventVersion1))

	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && findCallByID(&projection, "call_sub") != nil
	}, "both running tool calls")

	// Delivered on both feed and log with the same envelope ID: applies once.
	p1 := controlEvent(protocol.EventToolProgress, protocol.ToolProgressData{
		ToolCallID: "call_shell", Tool: "shell", MessageID: testMessage,
		Phase: "output", Delta: "hello ", Metadata: json.RawMessage(`{"shellID":"job_1"}`),
	}, protocol.ID(testSession))
	fake.publishBoth(protocol.ID(testSession), p1)
	p2 := controlEvent(protocol.EventToolProgress, protocol.ToolProgressData{
		ToolCallID: "call_shell", Tool: "shell", Phase: "output", Delta: "world",
	}, protocol.ID(testSession))
	fake.publishBoth(protocol.ID(testSession), p2)

	// Subagent metadata-only status progress: sessionID/running, no delta.
	subProgress := controlEvent(protocol.EventToolProgress, protocol.ToolProgressData{
		ToolCallID: "call_sub", Tool: "subagent", Phase: "status",
		Metadata: json.RawMessage(`{"sessionID":"ses_child_1","status":"running"}`),
	}, protocol.ID(testSession))
	fake.publishBoth(protocol.ID(testSession), subProgress)

	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		if !ok {
			return false
		}
		shell := findCallByID(&projection, "call_shell")
		sub := findCallByID(&projection, "call_sub")
		if shell == nil || sub == nil || len(shell.Content) != 1 || len(sub.Content) != 0 {
			return false
		}
		if shell.Content[0].Text.Or("") != "hello world" {
			return false
		}
		if shell.Metadata.Value["shellID"] == nil || sub.Metadata.Value["sessionID"] == nil {
			return false
		}
		var childID string
		_ = json.Unmarshal(sub.Metadata.Value["sessionID"], &childID)
		return childID == "ses_child_1"
	}, "progress content and metadata merged once")

	snapshot, ok := server.Session(protocol.ID(testSession))
	if !ok {
		t.Fatal("session missing")
	}
	beforeCall := *findCallByID(&snapshot, "call_shell")

	// Terminal success replaces preview content and terminal metadata wins.
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventToolSuccess,
		protocol.ToolSuccessData{ToolCallID: "call_shell", Tool: "shell",
			Content:    []protocol.ToolContentPart{{Type: "text", Text: "final output"}},
			Metadata:   json.RawMessage(`{"exitCode":0}`),
			DurationMs: 5,
		}, protocol.ID(testSession), 4, protocol.EventVersion1))

	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		if !ok {
			return false
		}
		c := findCallByID(&projection, "call_shell")
		return c != nil && c.Status == protocol.ToolCallStatusSuccess &&
			len(c.Content) == 1 && c.Content[0].Text.Or("") == "final output"
	}, "terminal tool.success")

	// Late progress after terminal and for an unknown call must be ignored.
	fake.publishLog(protocol.ID(testSession), controlEvent(protocol.EventToolProgress,
		protocol.ToolProgressData{ToolCallID: "call_shell", Phase: "output", Delta: "LATE",
			Metadata: json.RawMessage(`{"shellID":"job_wrong"}`)}, protocol.ID(testSession)))
	fake.publishLog(protocol.ID(testSession), controlEvent(protocol.EventToolProgress,
		protocol.ToolProgressData{ToolCallID: "call_missing", Phase: "output", Delta: "orphan"}, protocol.ID(testSession)))
	// Barrier on the same session projection confirms earlier frames reduced.
	fake.publishLog(protocol.ID(testSession), controlEvent(protocol.EventMessageDelta,
		protocol.MessageDeltaData{MessageID: testMessage, Text: "barrier"}, protocol.ID(testSession)))

	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Streaming != nil && projection.Streaming.Text == "barrier"
	}, "barrier delta")

	after, ok := server.Session(protocol.ID(testSession))
	if !ok {
		t.Fatal("session missing after late progress")
	}
	settled := findCallByID(&after, "call_shell")
	if settled == nil || settled.Status != protocol.ToolCallStatusSuccess ||
		settled.Content[0].Text.Or("") != "final output" {
		t.Errorf("settled call mutated by late progress: %+v", settled)
	}
	if _, leaked := settled.Metadata.Value["shellID"]; leaked {
		t.Errorf("late progress metadata leaked into settled call: %v", settled.Metadata.Value)
	}

	// Earlier snapshot never aliased the mutated call's slices or maps.
	snapAfter := *findCallByID(&after, "call_shell")
	if len(beforeCall.Content) != 1 || beforeCall.Content[0].Text.Or("") != "hello world" {
		t.Errorf("snapshot mutated retroactively: %+v", beforeCall.Content)
	}
	if snapAfter.ToolCallID != beforeCall.ToolCallID {
		t.Error("call identity changed")
	}
}
