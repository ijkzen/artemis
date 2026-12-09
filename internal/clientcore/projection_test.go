package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// TestProjectionFirstUserText protects the sidebar's provisional title: the
// earliest user message with text is the excerpt source, and a projection
// without one yields empty.
func TestProjectionFirstUserText(t *testing.T) {
	t.Parallel()

	proj := clientcore.SessionProjection{
		Messages: []protocol.Message{
			{ID: "msg_1", Role: protocol.MessageRoleUser, Text: ""},
			{ID: "msg_2", Role: protocol.MessageRoleAssistant, Text: "reply"},
			{ID: "msg_3", Role: protocol.MessageRoleUser, Text: "first prompt"},
		},
	}
	if got := proj.FirstUserText(); got != "first prompt" {
		t.Errorf("FirstUserText() = %q, want the first user text", got)
	}

	var empty clientcore.SessionProjection
	if got := empty.FirstUserText(); got != "" {
		t.Errorf("FirstUserText() on an empty projection = %q, want empty", got)
	}
}
