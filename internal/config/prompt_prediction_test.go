package config_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
)

// TestPromptPredictionDefaultsOnGlobalPatchAndScopeGuards protects the
// prompt-prediction setting contract: default on, patchable in the narrow
// global allowlist, explicit false in Values(), rejected for invalid types,
// and refused in project config (ADR-0002 token-cost authority).
func TestPromptPredictionDefaultsOnGlobalPatchAndScopeGuards(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	manager := config.New(config.Options{Home: f.home, ConfigHome: f.configHome})
	manager.Close() // disable fsnotify; Resolve/PatchGlobal still read fresh
	t.Cleanup(manager.Close)

	global := manager.Global()
	if !global.Settings.PromptPrediction {
		t.Fatal("PromptPrediction default = false, want true")
	}
	if raw, ok := global.Values()["promptPrediction"]; !ok || raw != true {
		t.Fatalf("Values()[promptPrediction] = %v (present=%v), want true", raw, ok)
	}

	off, err := manager.PatchGlobal(map[string]any{"promptPrediction": false})
	if err != nil {
		t.Fatalf("PatchGlobal(false): %v", err)
	}
	if off.Settings.PromptPrediction {
		t.Fatal("PatchGlobal(false) Settings.PromptPrediction = true")
	}
	if raw, ok := off.Values()["promptPrediction"]; !ok || raw != false {
		t.Fatalf("Values()[promptPrediction] after off = %v (present=%v), want explicit false", raw, ok)
	}
	// Resolution for a project inherits global false when project does not set it.
	if res := manager.Resolve(f.root); res.Settings.PromptPrediction {
		t.Fatal("project resolution = true, want global false inherited")
	}

	// Non-boolean patch values are refused before any write.
	_, err = manager.PatchGlobal(map[string]any{"promptPrediction": "no"})
	var invalid *config.InvalidPatchError
	if !errors.As(err, &invalid) {
		t.Fatalf("PatchGlobal(string) error = %v, want InvalidPatchError", err)
	}
	if manager.Global().Settings.PromptPrediction {
		t.Fatal("rejected patch mutated PromptPrediction from false back to true")
	}

	// Global file turn-on, then project tries to force it on/off: refused both ways.
	if _, err := manager.PatchGlobal(map[string]any{"promptPrediction": true}); err != nil {
		t.Fatalf("PatchGlobal(true): %v", err)
	}
	for _, setting := range []string{`true`, `false`} {
		writeFile(t, filepath.Join(f.root, ".artemis", "artemis.json"), `{"promptPrediction": `+setting+`}`)
		res := manager.Resolve(f.root)
		if !res.Settings.PromptPrediction {
			t.Fatalf("project promptPrediction=%s changed global true", setting)
		}
		foundScopeViolation := false
		for _, diag := range res.Diagnostics {
			if diag.Code == config.CodeScopeViolation && diag.Path == "promptPrediction" {
				foundScopeViolation = true
			}
		}
		if !foundScopeViolation {
			t.Fatalf("project promptPrediction=%s diagnostics = %+v, want CodeScopeViolation at promptPrediction", setting, res.Diagnostics)
		}
	}
}
