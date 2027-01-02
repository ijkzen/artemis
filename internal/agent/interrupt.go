package agent

import (
	"encoding/json"

	"github.com/ijkzen/artemis/protocol"
)

// ZCode interrupt markers (core/src/runtime/methods/interrupt-marker.ts).
// These are model-context reminders only: clients hide messages carrying
// protocol.MessageNoticeInterrupt and never render them as user bubbles.
const (
	interruptMarkerText        = "[Request interrupted by user]"
	interruptMarkerToolUseText = "[Request interrupted by user for tool use]"
	userStoppedToolResultText  = "The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). STOP what you are doing and wait for the user to tell you how to proceed."
)

func interruptMarkerMessage(duringTools bool) string {
	if duringTools {
		return interruptMarkerToolUseText
	}
	return interruptMarkerText
}

// markUserStoppedMetadata merges the userStopped flag into tool error metadata
// without disturbing existing fields or Error.Message.
func markUserStoppedMetadata(existing json.RawMessage) json.RawMessage {
	meta := map[string]any{}
	if len(existing) > 0 {
		if err := json.Unmarshal(existing, &meta); err != nil || meta == nil {
			meta = map[string]any{}
		}
	}
	meta[protocol.ToolUserStoppedMetadataKey] = true
	raw, err := json.Marshal(meta)
	if err != nil {
		return existing
	}
	return raw
}

// userStoppedToolResult reports whether a failed exchange's model-visible text
// should use ZCode's fixed user-stopped instruction. Only cleanly aborted
// tools marked on a user-stop boundary substitute the text: outcome_unknown
// tools keep their explicit unknown-side-effect warning, and the durable card
// content and error message stay untouched.
func userStoppedToolResult(err *protocol.ToolErrorData) bool {
	return err != nil && err.Type == "aborted" && protocol.ToolUserStoppedFlag(err.Metadata)
}

// userStopActive reports whether this tool batch is closing under an explicit
// user stop (not send-now preemption, shutdown, or inactivity), matching
// ZCode's !preserveQueueAutoDrainOnCancel gate.
func (t *stepTools) userStopActive() bool {
	return t != nil && t.execution != nil &&
		t.execution.userStop.Load() && t.execution.interruptReason() == protocol.InterruptReasonUser
}
