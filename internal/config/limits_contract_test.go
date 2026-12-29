package config_test

import (
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
)

// Invariant: the six removed non-OpenCode limits keys (executionsProvider,
// jobsSession, jobsGlobal, ptysWorkspace, ptysGlobal, inbox) are dropped with a
// warning before merging/decoding so old documents load cleanly, never raise a
// scope-violation error even with negative/raised values, never reach
// Settings.Limits, and never appear in ConfigRevision.Values()["limits"].
func TestRemovedLimitsKeysWarnAndAreIgnoredEverywhere(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, f.configHome+"/artemis.json", `{
		"limits": {
			"executionsProvider": 1, "jobsSession": 1, "jobsGlobal": 1,
			"ptysWorkspace": 1, "ptysGlobal": 1, "inbox": 1,
			"subagentFanOut": 6, "subagentDepth": 2
		}
	}`)
	writeFile(t, f.root+"/artemis.json", `{
		"limits": {
			"executionsProvider": 99, "jobsSession": 77, "jobsGlobal": 88,
			"ptysWorkspace": 44, "ptysGlobal": 55, "inbox": -5,
			"subagentFanOut": 2, "subagentDepth": 1
		}
	}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	if resolved.Degraded {
		t.Fatalf("Degraded = true, want false; warnings must not degrade document: %+v", resolved.Diagnostics)
	}
	wantLimits := config.Limits{SubagentDepth: 1, SubagentFanOut: 2}
	if resolved.Settings.Limits != wantLimits {
		t.Fatalf("Settings.Limits = %+v, want %+v", resolved.Settings.Limits, wantLimits)
	}

	valuesLimits, ok := resolved.Values()["limits"].(map[string]any)
	if !ok {
		t.Fatalf("Values()[limits] = %T, want map", resolved.Values()["limits"])
	}
	if len(valuesLimits) != 2 {
		t.Fatalf("Values()[limits] = %v, want only subagentDepth and subagentFanOut", valuesLimits)
	}
	removed := []string{
		"executionsProvider", "jobsSession", "jobsGlobal",
		"ptysWorkspace", "ptysGlobal", "inbox",
	}
	for _, key := range removed {
		if _, exists := valuesLimits[key]; exists {
			t.Errorf("Values()[limits] still contains removed key %q", key)
		}
		path := "limits." + key
		warnGlobal, warnProject := false, false
		for _, d := range resolved.Diagnostics {
			if d.Path != path {
				continue
			}
			if d.Severity == config.SeverityError {
				t.Errorf("removed key %s emitted error diagnostic: %+v", path, d)
			}
			if d.Code != config.CodeUnknownKey || d.Severity != config.SeverityWarning {
				t.Errorf("removed key %s diagnostic = %+v, want warning config_unknown_key", path, d)
				continue
			}
			if strings.Contains(d.Source, f.configHome) {
				warnGlobal = true
			}
			if strings.Contains(d.Source, f.root) {
				warnProject = true
			}
		}
		if !warnGlobal || !warnProject {
			t.Errorf("removed key %s warnings global=%v project=%v, want both layers warned", path, warnGlobal, warnProject)
		}
	}
}

// Invariant: ADR-0002 tighten-only <1 rejection applies ONLY to project-source
// subagentDepth/subagentFanOut (closing 0/-5 loosening bypasses), while global
// user config values <1 are never rejected by that rule at the config layer.
func TestSubagentLimitsProjectTightenOnlyAndGlobalFreedom(t *testing.T) {
	t.Parallel()

	t.Run("project non-positive and non-integer dropped while tighten survives", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		writeFile(t, f.configHome+"/artemis.json", `{"limits":{"subagentFanOut":5,"subagentDepth":3}}`)
		writeFile(t, f.root+"/artemis.json", `{"limits":{"subagentFanOut":0,"subagentDepth":-2}}`)

		resolved := newManager(t, f, config.Options{}).Resolve(f.root)
		if resolved.Settings.Limits.SubagentFanOut != 5 || resolved.Settings.Limits.SubagentDepth != 3 {
			t.Fatalf("Limits = %+v, want inherited global (fanOut=5, depth=3)", resolved.Settings.Limits)
		}
		for _, path := range []string{"limits.subagentFanOut", "limits.subagentDepth"} {
			foundScope := false
			for _, d := range resolved.Diagnostics {
				if d.Path == path && d.Code == config.CodeScopeViolation && d.Severity == config.SeverityError {
					foundScope = true
				}
			}
			if !foundScope {
				t.Errorf("missing config_project_scope_violation for %s in %+v", path, resolved.Diagnostics)
			}
		}

		f2 := newFixture(t)
		writeFile(t, f2.configHome+"/artemis.json", `{"limits":{"subagentFanOut":5,"subagentDepth":3}}`)
		writeFile(t, f2.root+"/artemis.json", `{"limits":{"subagentFanOut":"many","subagentDepth":"two"}}`)
		res2 := newManager(t, f2, config.Options{}).Resolve(f2.root)
		if res2.Settings.Limits.SubagentFanOut != 5 || res2.Settings.Limits.SubagentDepth != 3 {
			t.Fatalf("non-int project Limits = %+v, want inherited (5,3)", res2.Settings.Limits)
		}
		typeCount := 0
		for _, d := range res2.Diagnostics {
			if (d.Path == "limits.subagentFanOut" || d.Path == "limits.subagentDepth") && d.Code == config.CodeInvalidType {
				typeCount++
			}
		}
		if typeCount != 2 {
			t.Fatalf("non-int project diagnostics count = %d, want 2: %+v", typeCount, res2.Diagnostics)
		}
	})

	t.Run("project tighten and lowerSection raise still enforced", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		writeFile(t, f.configHome+"/artemis.json", `{"limits":{"subagentFanOut":5,"subagentDepth":3}}`)
		writeFile(t, f.root+"/artemis.json", `{"limits":{"subagentFanOut":8}}`)
		resRaise := newManager(t, f, config.Options{}).Resolve(f.root)
		if resRaise.Settings.Limits.SubagentFanOut != 5 {
			t.Fatalf("raising project subagentFanOut survived: got %d want 5", resRaise.Settings.Limits.SubagentFanOut)
		}
		hasDiagnostic(t, resRaise.Diagnostics, config.CodeScopeViolation)

		fLower := newFixture(t)
		writeFile(t, fLower.configHome+"/artemis.json", `{"limits":{"subagentFanOut":5,"subagentDepth":3}}`)
		writeFile(t, fLower.root+"/artemis.json", `{"limits":{"subagentFanOut":1,"subagentDepth":1}}`)
		resLower := newManager(t, fLower, config.Options{}).Resolve(fLower.root)
		if resLower.Settings.Limits.SubagentFanOut != 1 || resLower.Settings.Limits.SubagentDepth != 1 {
			t.Fatalf("tightening project Limits = %+v, want (1,1)", resLower.Settings.Limits)
		}
	})

	t.Run("global non-positive values are not scope-rejected by <1 rule", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		writeFile(t, f.configHome+"/artemis.json", `{"limits":{"subagentFanOut":0,"subagentDepth":0}}`)
		resZero := newManager(t, f, config.Options{}).Resolve(f.root)
		for _, d := range resZero.Diagnostics {
			if strings.HasPrefix(d.Path, "limits.") && d.Severity == config.SeverityError {
				t.Fatalf("global limits.<key> got error diagnostic despite user authority: %+v", d)
			}
		}
		if resZero.Settings.Limits.SubagentFanOut != 0 || resZero.Settings.Limits.SubagentDepth != 0 {
			t.Fatalf("global 0 limits = %+v, want (0,0) passed through config layer", resZero.Settings.Limits)
		}

		fNeg := newFixture(t)
		writeFile(t, fNeg.configHome+"/artemis.json", `{"limits":{"subagentFanOut":-5,"subagentDepth":-1}}`)
		resNeg := newManager(t, fNeg, config.Options{}).Resolve(fNeg.root)
		for _, d := range resNeg.Diagnostics {
			if strings.HasPrefix(d.Path, "limits.") && d.Severity == config.SeverityError {
				t.Fatalf("global negative limits.<key> got error diagnostic: %+v", d)
			}
		}
		if resNeg.Settings.Limits.SubagentFanOut != -5 || resNeg.Settings.Limits.SubagentDepth != -1 {
			t.Fatalf("global negative limits = %+v, want (-5,-1)", resNeg.Settings.Limits)
		}
	})
}
