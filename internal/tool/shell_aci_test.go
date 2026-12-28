package tool_test

import (
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/tool"
)

// Invariant: shell description and background ack tell the model completion
// notifications arrive automatically and polling is wasteful (P1-3).
func TestShellDescriptionDiscouragesPolling(t *testing.T) {
	t.Parallel()
	desc := (&tool.Shell{}).Description()
	if !strings.Contains(strings.ToLower(desc), "poll") || !strings.Contains(strings.ToLower(desc), "notif") {
		t.Errorf("shell description lacks anti-polling/notification guidance: %q", desc)
	}
}
