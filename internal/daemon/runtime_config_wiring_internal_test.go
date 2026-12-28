package daemon

import (
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/config"
)

// Invariant: configured subagent depth/fanout reach agent options when the
// caller did not explicitly override them.
func TestApplyAgentLimitSettingsFromConfigAndExplicitOverrides(t *testing.T) {
	t.Parallel()

	settings := config.DefaultSettings()
	settings.Limits.SubagentDepth = 3
	settings.Limits.SubagentFanOut = 2

	got := applyAgentLimitSettings(agent.Options{}, settings)
	if got.MaxSubagentDepth != 3 || got.MaxSubagentFanOut != 2 {
		t.Errorf("mapped limits = (%d, %d), want (3, 2)", got.MaxSubagentDepth, got.MaxSubagentFanOut)
	}

	explicit := applyAgentLimitSettings(agent.Options{MaxSubagentDepth: 4, MaxSubagentFanOut: 5}, settings)
	if explicit.MaxSubagentDepth != 4 || explicit.MaxSubagentFanOut != 5 {
		t.Errorf("explicit options overridden: (%d, %d), want (4, 5)", explicit.MaxSubagentDepth, explicit.MaxSubagentFanOut)
	}
}
