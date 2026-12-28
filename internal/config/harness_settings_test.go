package config_test

import (
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
)

// Invariant: harness section decodes all P1 switches, budgets and stop hook
// commands from global config JSONC (P1 rollout requirement).
func TestHarnessSettingsDecodeFromGlobalConfig(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.jsonc"), `{
		"harness": {
			"repeatGuard": false,
			"noActionGuard": false,
			"anomalyWarningBudget": 5,
			"streamLoopGuard": true,
			"maxSteps": 150,
			"verifyEditGuard": false,
			"maxVerifyNudges": 2,
			"maxStopHookContinuations": 4,
			"editPrefixStrip": false,
			"editLineTrimmed": true,
			"maxRetries": 3,
			"stopHooks": [{"command": ["/bin/sh", "-c", "echo hi"], "timeoutMs": 12345}]
		}
	}`)
	manager := newManager(t, f, config.Options{})
	h := manager.Global().Settings.Harness

	if h.RepeatGuard == nil || *h.RepeatGuard {
		t.Errorf("repeatGuard = %v, want explicit false", h.RepeatGuard)
	}
	if h.NoActionGuard == nil || *h.NoActionGuard {
		t.Errorf("noActionGuard = %v, want explicit false", h.NoActionGuard)
	}
	if h.AnomalyWarningBudget != 5 {
		t.Errorf("anomalyWarningBudget = %d, want 5", h.AnomalyWarningBudget)
	}
	if h.StreamLoopGuard == nil || !*h.StreamLoopGuard {
		t.Errorf("streamLoopGuard = %v, want explicit true", h.StreamLoopGuard)
	}
	if h.MaxSteps != 150 {
		t.Errorf("maxSteps = %d, want 150", h.MaxSteps)
	}
	if h.VerifyEditGuard == nil || *h.VerifyEditGuard {
		t.Errorf("verifyEditGuard = %v, want explicit false", h.VerifyEditGuard)
	}
	if h.MaxVerifyNudges != 2 || h.MaxStopHookContinuations != 4 {
		t.Errorf("verify/stop budgets = %d/%d, want 2/4", h.MaxVerifyNudges, h.MaxStopHookContinuations)
	}
	if h.EditPrefixStrip == nil || *h.EditPrefixStrip {
		t.Errorf("editPrefixStrip = %v, want explicit false", h.EditPrefixStrip)
	}
	if h.EditLineTrimmed == nil || !*h.EditLineTrimmed {
		t.Errorf("editLineTrimmed = %v, want explicit true", h.EditLineTrimmed)
	}
	if h.MaxRetries == nil || *h.MaxRetries != 3 {
		t.Errorf("maxRetries = %v, want 3", h.MaxRetries)
	}
	if len(h.StopHooks) != 1 || len(h.StopHooks[0].Command) != 3 || h.StopHooks[0].TimeoutMs != 12345 {
		t.Errorf("stopHooks = %+v, want decoded command and timeoutMs", h.StopHooks)
	}
}

// Invariant: harness is a global-only section (ADR-0002): project artemis.json
// cannot inject stopHooks commands or disable/weaken guardrails, and invalid
// field types produce diagnostics.
func TestHarnessSectionIsGlobalOnlyAndValidated(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"harness": {"maxSteps": 50, "verifyEditGuard": true}
	}`)
	workspace := t.TempDir()
	writeFile(t, filepath.Join(workspace, "artemis.json"), `{
		"harness": {
			"maxSteps": 1,
			"verifyEditGuard": false,
			"stopHooks": [{"command": ["/bin/echo", "untrusted"]}]
		}
	}`)
	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(workspace)
	h := resolved.Settings.Harness

	if h.MaxSteps != 50 {
		t.Errorf("project overrode global maxSteps: got %d, want 50", h.MaxSteps)
	}
	if h.VerifyEditGuard == nil || !*h.VerifyEditGuard {
		t.Errorf("project disabled verifyEditGuard: %+v", h.VerifyEditGuard)
	}
	if len(h.StopHooks) != 0 {
		t.Errorf("project injected stopHooks: %+v", h.StopHooks)
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeScopeViolation)

	// Invalid types/negative bounds emit field-specific diagnostics.
	f2 := newFixture(t)
	writeFile(t, filepath.Join(f2.configHome, "artemis.json"), `{
		"harness": {"repeatGuard": "yes-please", "maxSteps": -3, "maxRetries": -2}
	}`)
	m2 := newManager(t, f2, config.Options{})
	r2 := m2.Global()
	hasDiagnostic(t, r2.Diagnostics, config.CodeInvalidType)
	if r2.Settings.Harness.MaxSteps != 0 || r2.Settings.Harness.MaxRetries != nil {
		t.Errorf("invalid negative bounds survived decode: %+v", r2.Settings.Harness)
	}
}
