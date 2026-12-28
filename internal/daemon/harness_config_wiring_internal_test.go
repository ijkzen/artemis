package daemon

import (
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/config"
)

// Invariant: global harness settings map into agent.Options without clobbering
// explicit caller-injected options, and maxRetries=0 in config explicitly
// disables retries (mapped to -1 sentinel) while nil keeps default (P1-5).
func TestApplyHarnessAgentSettingsPreservesExplicitAndMapsRetries(t *testing.T) {
	t.Parallel()

	tr := true
	fa := false
	mr0 := 0
	mr7 := 7

	base := agent.Options{}
	got := applyHarnessAgentSettings(base, config.HarnessSettings{
		RepeatGuard:     &fa,
		MaxSteps:        120,
		StreamLoopGuard: &tr,
		MaxRetries:      &mr0,
		StopHooks:       []config.StopHookSetting{{Command: []string{"echo", "hi"}, TimeoutMs: 500}},
	})
	if got.Harness.RepeatGuard == nil || *got.Harness.RepeatGuard {
		t.Errorf("RepeatGuard not mapped from config false")
	}
	if got.Harness.MaxSteps != 120 || !got.Harness.StreamLoopGuard {
		t.Errorf("MaxSteps/StreamLoopGuard not mapped: %+v", got.Harness)
	}
	if got.MaxRetries != -1 {
		t.Errorf("config maxRetries=0 -> agent.MaxRetries %d, want -1 (disables retries)", got.MaxRetries)
	}
	if len(got.Harness.StopHooks) != 1 || got.Harness.StopHooks[0].Command[1] != "hi" {
		t.Errorf("StopHooks not converted: %+v", got.Harness.StopHooks)
	}

	// Explicit caller options win over config.
	explicit := agent.Options{
		MaxRetries: 4,
		Harness: agent.HarnessOptions{
			RepeatGuard: &tr,
			MaxSteps:    9,
			StopHooks:   []agent.StopHookCommand{{Command: []string{"true"}}},
		},
	}
	got2 := applyHarnessAgentSettings(explicit, config.HarnessSettings{
		RepeatGuard: &fa,
		MaxSteps:    120,
		MaxRetries:  &mr7,
		StopHooks:   []config.StopHookSetting{{Command: []string{"echo", "other"}}},
	})
	if got2.MaxRetries != 4 || got2.Harness.MaxSteps != 9 ||
		got2.Harness.RepeatGuard == nil || !*got2.Harness.RepeatGuard ||
		len(got2.Harness.StopHooks) != 1 || got2.Harness.StopHooks[0].Command[0] != "true" {
		t.Errorf("explicit caller options were overwritten by config: %+v", got2)
	}

	// Config maxRetries=7 maps when caller left default 0.
	got3 := applyHarnessAgentSettings(agent.Options{}, config.HarnessSettings{MaxRetries: &mr7})
	if got3.MaxRetries != 7 {
		t.Errorf("config maxRetries=7 -> %d, want 7", got3.MaxRetries)
	}
}
