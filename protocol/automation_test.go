package protocol_test

import (
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// Automation run IDs are built and parsed through one protocol helper so the
// scheduler, agent runtime, and tests share a single format.
func TestAutomationRunIDRoundTrip(t *testing.T) {
	t.Parallel()
	const automationID = "aut_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	scheduled := protocol.AutomationRunID(automationID, 1_730_000_000_000)
	if scheduled != automationID+":1730000000000" {
		t.Errorf("scheduled run ID = %q", scheduled)
	}
	if id, ok := protocol.AutomationIDFromRunID(scheduled); !ok || id != automationID {
		t.Errorf("parse scheduled = %q, %v", id, ok)
	}
	manual := protocol.ManualAutomationRunID(automationID, "run_0192f3a0-7b1c-7d2e-8f3a-123456789abc")
	if manual != automationID+":manual:run_0192f3a0-7b1c-7d2e-8f3a-123456789abc" {
		t.Errorf("manual run ID = %q", manual)
	}
	if id, ok := protocol.AutomationIDFromRunID(manual); !ok || id != automationID {
		t.Errorf("parse manual = %q, %v", id, ok)
	}
	for _, invalid := range []string{"", "aut_1", ":1730", "aut_1:", "aut_1:manual:", "aut_1:0", "aut_1:-1", "aut_1:not-a-number"} {
		if id, ok := protocol.AutomationIDFromRunID(invalid); ok || id != "" {
			t.Errorf("parse %q = %q, %v; want invalid", invalid, id, ok)
		}
	}
}
