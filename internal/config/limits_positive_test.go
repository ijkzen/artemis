package config_test

import (
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
)

// Invariant: project `limits` values that are 0 or negative must never disable,
// reset to default, or otherwise loosen a positive global limit (ADR-0002).
// Non-positive values are dropped at normalization so the global value survives.
func TestProjectNonPositiveLimitsCannotLoosenGlobalLimits(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		global  string
		project string
		check   func(l config.Limits) int
		want    int
	}{
		{
			name:    "negative inbox cannot disable inbox cap",
			global:  `{"limits":{"inbox":40}}`,
			project: `{"limits":{"inbox":-5}}`,
			check:   func(l config.Limits) int { return l.Inbox },
			want:    40,
		},
		{
			name:    "zero inbox cannot reset to default 100",
			global:  `{"limits":{"inbox":40}}`,
			project: `{"limits":{"inbox":0}}`,
			check:   func(l config.Limits) int { return l.Inbox },
			want:    40,
		},
		{
			name:    "negative executionsProvider rejected",
			global:  `{"limits":{"executionsProvider":3}}`,
			project: `{"limits":{"executionsProvider":-1}}`,
			check:   func(l config.Limits) int { return l.ExecutionsProvider },
			want:    3,
		},
		{
			name:    "zero executionsProvider rejected",
			global:  `{"limits":{"executionsProvider":3}}`,
			project: `{"limits":{"executionsProvider":0}}`,
			check:   func(l config.Limits) int { return l.ExecutionsProvider },
			want:    3,
		},
		{
			name:    "zero subagentFanOut cannot reset default 4 over global 2",
			global:  `{"limits":{"subagentFanOut":2}}`,
			project: `{"limits":{"subagentFanOut":0}}`,
			check:   func(l config.Limits) int { return l.SubagentFanOut },
			want:    2,
		},
		{
			name:    "negative subagentDepth rejected",
			global:  `{"limits":{"subagentDepth":2}}`,
			project: `{"limits":{"subagentDepth":-2}}`,
			check:   func(l config.Limits) int { return int(l.SubagentDepth) },
			want:    2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			writeFile(t, f.configHome+"/artemis.json", tc.global)
			writeFile(t, f.root+"/.artemis/artemis.json", tc.project)

			m := newManager(t, f, config.Options{})
			resolved := m.Resolve(f.root)
			if got := tc.check(resolved.Settings.Limits); got != tc.want {
				t.Fatalf("limit = %d, want %d (project non-positive value must not override); diagnostics=%+v",
					got, tc.want, resolved.Diagnostics)
			}

			foundScope := false
			for _, d := range resolved.Diagnostics {
				if d.Code == config.CodeScopeViolation && strings.HasPrefix(d.Path, "limits.") {
					foundScope = true
				}
			}
			if !foundScope {
				t.Fatalf("expected config_project_scope_violation diagnostic for limits.*, got %+v", resolved.Diagnostics)
			}
		})
	}
}

// Invariant: non-positive values in global limits fall back to the positive
// built-in default instead of silently meaning "unlimited", positive project
// lowering continues to work, and CachedSettings agrees without disk re-reads.
func TestLimitsGlobalNonPositiveRejectedAndPositiveLoweringWorks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	writeFile(t, f.configHome+"/artemis.json",
		`{"limits":{"executionsProvider":0,"inbox":-3,"jobsSession":25}}`)
	writeFile(t, f.root+"/.artemis/artemis.json",
		`{"limits":{"executionsProvider":2,"jobsSession":10}}`)

	m := newManager(t, f, config.Options{})

	g := m.Resolve("").Settings.Limits
	if g.ExecutionsProvider != 4 {
		t.Errorf("global executionsProvider after invalid 0 = %d, want built-in default 4", g.ExecutionsProvider)
	}
	if g.Inbox != 100 {
		t.Errorf("global inbox after invalid -3 = %d, want built-in default 100", g.Inbox)
	}
	if g.JobsSession != 25 {
		t.Errorf("global jobsSession = %d, want 25", g.JobsSession)
	}

	p := m.Resolve(f.root).Settings.Limits
	if p.ExecutionsProvider != 2 || p.JobsSession != 10 {
		t.Errorf("project positive lowering = %+v, want executionsProvider=2 jobsSession=10", p)
	}

	if got := m.CachedSettings("").Limits.ExecutionsProvider; got != 4 {
		t.Errorf("CachedSettings(\"\") executionsProvider = %d, want 4", got)
	}
	if got := m.CachedSettings(f.root).Limits.JobsSession; got != 10 {
		t.Errorf("CachedSettings(root) jobsSession = %d, want 10", got)
	}
	// Unwatched root falls back to cached global settings without touching disk.
	if got := m.CachedSettings(t.TempDir()).Limits.JobsSession; got != 25 {
		t.Errorf("CachedSettings(unknown root) jobsSession = %d, want cached global 25", got)
	}
}
